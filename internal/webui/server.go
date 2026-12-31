// Package webui provides a JSON API for a human to resolve books the
// automated sync could not match deterministically (via
// hardcover.Client.FindBookByISBN) to a Hardcover book_id. It is the
// human-supervised fuzzy match path: a person reviews the
// hardcover.Client.SearchBooks results and picks the match, in contrast to
// internal/sync's resolveByFuzzyMatch, which applies a confidence-scored
// fuzzy title/author match automatically. The actual UI is a React SPA
// (see frontend/) that consumes this API; the built SPA (frontend/dist) is
// embedded and served for any request that doesn't match /api/*, with a
// client-side-routing fallback to index.html (see static.go).
package webui

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	gosync "sync"

	"github.com/kbuechl/audible-hardcover-sync/internal/audible"
	"github.com/kbuechl/audible-hardcover-sync/internal/hardcover"
	"github.com/kbuechl/audible-hardcover-sync/internal/state"
)

// HardcoverSearcher is the subset of *hardcover.Client this package needs,
// so tests can substitute a fake instead of hitting the real API.
type HardcoverSearcher interface {
	SearchBooks(ctx context.Context, query string, perPage int) ([]hardcover.SearchResult, error)
	FetchCoverURLs(ctx context.Context, bookIDs []int64) (map[int64]string, error)
}

type Server struct {
	store *state.Store
	hc    HardcoverSearcher

	// Set by WithService; nil when only the match endpoints are served.
	svc     Service
	syncCtx context.Context
	testURL func(string) error

	version string

	// testImporter replaces the Hardcover client in tests.
	testImporter AudibleImporter
	// testFixer replaces the Hardcover client for Fix editions in tests.
	testFixer EditionFixer
	// testDater and testAudibleLibrary replace Hardcover and Audible for
	// Fix read dates in tests.
	testDater          ReadDater
	testAudibleLibrary func(context.Context) ([]audible.LibraryItem, error)
	// queueWake tells the import queue's worker an import was queued.
	queueWake chan struct{}
	// bookOps marks a book busy with an import, a match, a Not wanted or a
	// dismiss, so conflicting changes to one book don't run at once.
	bookOps gosync.Map
}

// WithVersion sets the build version reported by /api/status.
func (s *Server) WithVersion(v string) *Server {
	s.version = v
	return s
}

func New(store *state.Store, hc HardcoverSearcher) *Server {
	return &Server{store: store, hc: hc, queueWake: make(chan struct{}, 1)}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/unmatched", s.handleAPIUnmatchedList)
	mux.HandleFunc("GET /api/unmatched/{asin}", s.handleAPIUnmatchedDetail)
	mux.HandleFunc("GET /api/search", s.handleAPISearch)
	mux.HandleFunc("POST /api/resolve", s.handleAPIResolve)
	mux.HandleFunc("POST /api/audible-import", s.handleAudibleImport)
	mux.HandleFunc("GET /api/import-queue", s.handleImportQueue)
	mux.HandleFunc("GET /api/import-queue/{asin}", s.handleQueuedImport)
	mux.HandleFunc("GET /api/import-queue/add-missing", s.handleAddMissingPreview)
	mux.HandleFunc("POST /api/import-queue/add-missing", s.handleAddAllMissing)
	mux.HandleFunc("POST /api/import-queue/cancel", s.handleCancelImports)
	mux.HandleFunc("POST /api/import-queue/clear", s.handleClearImports)
	mux.HandleFunc("POST /api/import-queue/{asin}/cancel", s.handleCancelImport)
	mux.HandleFunc("POST /api/import-queue/{asin}/remove", s.handleRemoveImport)
	mux.HandleFunc("GET /api/edition-fixes", s.handleEditionFixes)
	mux.HandleFunc("GET /api/edition-fixes/preview", s.handleEditionFixPreview)
	mux.HandleFunc("POST /api/edition-fixes", s.handleQueueEditionFixes)
	mux.HandleFunc("POST /api/edition-fixes/cancel", s.handleCancelEditionFixes)
	mux.HandleFunc("POST /api/edition-fixes/clear", s.handleClearEditionFixes)
	mux.HandleFunc("POST /api/edition-fixes/{asin}/put-back", s.handlePutBackEdition)
	mux.HandleFunc("POST /api/edition-fixes/{asin}/retry", s.handleRetryEditionFix)
	mux.HandleFunc("GET /api/read-date-fixes", s.handleReadDateFixes)
	mux.HandleFunc("GET /api/read-date-fixes/preview", s.handleReadDatePreview)
	mux.HandleFunc("POST /api/read-date-fixes", s.handleQueueReadDateFixes)
	mux.HandleFunc("POST /api/read-date-fixes/cancel", s.handleCancelReadDateFixes)
	mux.HandleFunc("POST /api/read-date-fixes/clear", s.handleClearReadDateFixes)
	mux.HandleFunc("POST /api/read-date-fixes/{readID}/put-back", s.handlePutBackReadDates)
	mux.HandleFunc("GET /api/editions/missing", s.handleMissingEditions)
	mux.HandleFunc("POST /api/editions/{asin}/dismiss", s.handleDismissEdition)
	if s.svc != nil {
		s.registerServiceRoutes(mux)
	}
	mux.Handle("/", spaHandler())
	return mux
}

type unmatchedBookDTO struct {
	ASIN            string  `json:"asin"`
	Title           string  `json:"title"`
	Author          string  `json:"author"`
	Status          string  `json:"status"`
	PercentComplete float64 `json:"percentComplete"`
	CoverURL        string  `json:"coverUrl,omitempty"`
	// ImportPending means an Audible import started and Hardcover was
	// still fetching it. Only the detail endpoint sets it.
	ImportPending bool `json:"importPending,omitempty"`
}

func toUnmatchedBookDTO(bs state.BookState) unmatchedBookDTO {
	return unmatchedBookDTO{
		ASIN:            bs.ASIN,
		Title:           bs.Title,
		Author:          bs.Author,
		Status:          string(bs.Status),
		PercentComplete: bs.PercentComplete,
		CoverURL:        bs.CoverURL,
	}
}

func (s *Server) handleAPIUnmatchedList(w http.ResponseWriter, r *http.Request) {
	items, err := s.store.ListUnmatched()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	// Held and Not wanted books belong on the Review page, not in Matches.
	var hidden map[string]bool
	if s.svc != nil {
		asins := make([]string, len(items))
		for i, bs := range items {
			asins[i] = bs.ASIN
		}
		if hidden, err = s.svc.HiddenFromMatches(asins); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	}
	dtos := make([]unmatchedBookDTO, 0, len(items))
	for _, bs := range items {
		if hidden[bs.ASIN] {
			continue
		}
		dtos = append(dtos, toUnmatchedBookDTO(bs))
	}
	writeJSON(w, http.StatusOK, dtos)
}

func (s *Server) handleAPIUnmatchedDetail(w http.ResponseWriter, r *http.Request) {
	asin := r.PathValue("asin")
	bs, err := s.store.Get(asin)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if bs == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	dto := toUnmatchedBookDTO(*bs)
	pending, err := s.store.PendingImport(asin)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	dto.ImportPending = pending != nil
	writeJSON(w, http.StatusOK, dto)
}

type searchResultDTO struct {
	ID          int64    `json:"id"`
	Title       string   `json:"title"`
	AuthorNames []string `json:"authorNames"`
	ReleaseYear int      `json:"releaseYear,omitempty"`
	Slug        string   `json:"slug"`
	CoverURL    string   `json:"coverUrl,omitempty"`
}

func (s *Server) handleAPISearch(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query().Get("q")
	if query == "" {
		writeJSON(w, http.StatusOK, []searchResultDTO{})
		return
	}

	searcher := s.hc
	if s.svc != nil {
		hc := s.svc.Hardcover()
		if hc == nil {
			writeError(w, http.StatusServiceUnavailable, errors.New("Hardcover isn't connected: add your API token in Settings"))
			return
		}
		searcher = hc
	}

	results, err := searcher.SearchBooks(r.Context(), query, 10)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}

	ids := make([]int64, len(results))
	for i, r := range results {
		ids[i] = r.ID
	}
	// A cover-lookup failure is not fatal to the search response — the
	// candidate matches themselves are still useful without cover art, and
	// the frontend renders a placeholder tile for any book with no
	// (or unresolved) cover URL.
	covers, err := searcher.FetchCoverURLs(r.Context(), ids)
	if err != nil {
		covers = map[int64]string{}
	}

	dtos := make([]searchResultDTO, len(results))
	for i, res := range results {
		dtos[i] = searchResultDTO{
			ID:          res.ID,
			Title:       res.Title,
			AuthorNames: res.AuthorNames,
			ReleaseYear: res.ReleaseYear,
			Slug:        res.Slug,
			CoverURL:    covers[res.ID],
		}
	}
	writeJSON(w, http.StatusOK, dtos)
}

type resolveRequest struct {
	ASIN            string `json:"asin"`
	HardcoverBookID *int64 `json:"hardcoverBookId"`
}

func (s *Server) handleAPIResolve(w http.ResponseWriter, r *http.Request) {
	var req resolveRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if req.ASIN == "" || req.HardcoverBookID == nil {
		http.Error(w, "asin and hardcoverBookId are required", http.StatusBadRequest)
		return
	}
	release, busy := s.claimBook(req.ASIN, "match")
	if busy != "" {
		http.Error(w, busyError(busy).Error(), http.StatusConflict)
		return
	}
	defer release()

	// Deliberately do NOT carry forward existing Status/PercentComplete
	// here. Status is left at its zero value ("") so that sync.Run's
	// unchanged-skip check (prior.Status == newly-computed status) can
	// never match a real state.Status constant, which forces the next sync
	// pass to treat this book as changed and actually call
	// Hardcover.InsertUserBook using the HardcoverBookID cached here.
	// Preserving the prior Status used to make a freshly-resolved book look
	// "unchanged" on the very next run, so it silently never got synced to
	// Hardcover — see the final whole-branch review finding this fixed.
	bs := state.BookState{
		ASIN:              req.ASIN,
		HardcoverBookID:   req.HardcoverBookID,
		Unmatched:         false,
		NotifiedUnmatched: false,
	}
	if err := s.store.Upsert(bs); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}
