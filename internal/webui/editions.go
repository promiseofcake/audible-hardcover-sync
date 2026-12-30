package webui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/kbuechl/audible-hardcover-sync/internal/hardcover"
	"github.com/kbuechl/audible-hardcover-sync/internal/matcher"
	"github.com/kbuechl/audible-hardcover-sync/internal/state"
)

// AudibleImporter runs Hardcover's Audible import, which adds an audiobook
// edition, with Audible's metadata, to Hardcover's shared catalog. Only the
// user's own press of an Add button calls it; the sync never does.
type AudibleImporter interface {
	SearchBooks(ctx context.Context, query string, perPage int) ([]hardcover.SearchResult, error)
	ImportAudible(ctx context.Context, asin string, bookID *int64) (hardcover.AudibleImport, error)
	CheckAudibleImport(ctx context.Context, asin string, bookID *int64) (hardcover.AudibleImport, error)
}

// catalogScopeMessage explains ErrInsufficientScope to the user.
const catalogScopeMessage = "Your Hardcover token can't add books to Hardcover's catalog. " +
	"On hardcover.app, under Settings → API, create a token that also has the write:catalog:append scope, " +
	"then save it under Setup."

func (s *Server) importer() (AudibleImporter, error) {
	if s.svc != nil {
		hc := s.svc.Hardcover()
		if hc == nil {
			return nil, errors.New("Hardcover isn't connected: add your API token in Settings")
		}
		return hc, nil
	}
	if imp, ok := s.hc.(AudibleImporter); ok {
		return imp, nil
	}
	return nil, errors.New("Hardcover isn't connected")
}

type missingEditionDTO struct {
	ASIN            string `json:"asin"`
	Title           string `json:"title"`
	Author          string `json:"author"`
	CoverURL        string `json:"coverUrl,omitempty"`
	HardcoverBookID int64  `json:"hardcoverBookId"`
	Slug            string `json:"slug,omitempty"`
	// HasAudiobook is true when Hardcover has an audiobook edition that
	// isn't linked to this ASIN, false when it has none at all.
	HasAudiobook bool `json:"hasAudiobook"`
}

func (s *Server) handleMissingEditions(w http.ResponseWriter, r *http.Request) {
	recs, err := s.store.ListMissingAudio()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	out := make([]missingEditionDTO, 0, len(recs))
	for _, rec := range recs {
		out = append(out, missingEditionDTO{
			ASIN: rec.ASIN, Title: rec.Title, Author: rec.Author, CoverURL: rec.CoverURL,
			HardcoverBookID: rec.BookID, Slug: rec.Slug, HasAudiobook: rec.Audiobook,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleDismissEdition(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err)
		return
	}
	if err := s.store.DismissEdition(r.PathValue("asin")); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type audibleImportRequest struct {
	ASIN string `json:"asin"`
	// HardcoverBookID adds the audiobook edition to this existing book.
	// Without it Hardcover finds or creates the book.
	HardcoverBookID *int64 `json:"hardcoverBookId"`
	// Check only reads where an earlier import stands.
	Check bool `json:"check"`
}

type audibleImportResponse struct {
	Status          string `json:"status"` // "added" or "pending"
	HardcoverBookID int64  `json:"hardcoverBookId,omitempty"`
	EditionID       int64  `json:"editionId,omitempty"`
	Slug            string `json:"slug,omitempty"`
	// Linked is false when Hardcover reused an edition without linking the
	// ASIN to it; the match is still saved.
	Linked bool `json:"linked"`
}

// existingBook looks for exactly one Hardcover book with the same title
// (a subtitle on one side only is allowed) and author as bs, so an import without a chosen book adds the audiobook
// edition there instead of creating a duplicate book. It returns nil when
// there is none, or more than one.
func existingBook(ctx context.Context, imp AudibleImporter, bs state.BookState) (*int64, error) {
	if matcher.NormalizeTitle(bs.Title) == "" {
		return nil, nil
	}
	author := matcher.NormalizeAuthor(bs.Author)
	results, err := imp.SearchBooks(ctx, strings.TrimSpace(bs.Title+" "+bs.Author), 10)
	if err != nil {
		return nil, err
	}
	var found []int64
	for _, r := range results {
		if !matcher.TitlesMatch(bs.Title, r.Title) {
			continue
		}
		if author != "" && !slices.ContainsFunc(r.AuthorNames, func(a string) bool { return matcher.NormalizeAuthor(a) == author }) {
			continue
		}
		if !slices.Contains(found, r.ID) {
			found = append(found, r.ID)
		}
	}
	if len(found) != 1 {
		return nil, nil
	}
	return &found[0], nil
}

// checkSameOrigin refuses a request another site's page made, so a page
// the user visits can't make their token write to Hardcover's catalog. A
// browser marks such requests with Sec-Fetch-Site, or with an Origin that
// isn't this server. Requests without either header (curl, old
// browsers) pass.
func checkSameOrigin(r *http.Request) error {
	switch r.Header.Get("Sec-Fetch-Site") {
	case "same-origin", "none":
		// The browser vouches for it, even behind a proxy that rewrites Host.
		return nil
	case "":
	default:
		return errors.New("refused a request from another site")
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || !strings.EqualFold(u.Host, r.Host) {
			return errors.New("refused a request from another site")
		}
	}
	return nil
}

// handleAudibleImport imports a book from the user's Audible library into
// Hardcover's catalog and matches the book to the result.
func (s *Server) handleAudibleImport(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err)
		return
	}
	// A JSON content type can't be sent by a plain cross-site form or
	// fetch without a preflight this server never answers.
	if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(strings.ToLower(strings.TrimSpace(ct)), "application/json") {
		writeError(w, http.StatusUnsupportedMediaType, errors.New("send the request as application/json"))
		return
	}
	var req audibleImportRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, errors.New("invalid request body"))
		return
	}
	req.ASIN = strings.TrimSpace(req.ASIN)
	if req.ASIN == "" {
		writeError(w, http.StatusBadRequest, errors.New("asin is required"))
		return
	}
	if s.svc != nil && s.svc.Syncing() {
		writeError(w, http.StatusConflict, errors.New("a sync is running: try again when it finishes"))
		return
	}
	// Only books from the user's own Audible library can be imported.
	bs, err := s.store.Get(req.ASIN)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if bs == nil {
		writeError(w, http.StatusNotFound, fmt.Errorf("%s isn't in your synced Audible library", req.ASIN))
		return
	}
	imp, err := s.importer()
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, err)
		return
	}

	// A check uses the same anchor as the import it checks.
	if req.HardcoverBookID == nil {
		id, err := existingBook(r.Context(), imp, *bs)
		if err != nil {
			writeError(w, http.StatusBadGateway, fmt.Errorf("couldn't check Hardcover for this book before adding it: %v", err))
			return
		}
		req.HardcoverBookID = id
	}

	var res hardcover.AudibleImport
	if req.Check {
		res, err = imp.CheckAudibleImport(r.Context(), req.ASIN, req.HardcoverBookID)
	} else {
		res, err = imp.ImportAudible(r.Context(), req.ASIN, req.HardcoverBookID)
	}
	switch {
	case errors.Is(err, hardcover.ErrInsufficientScope):
		writeError(w, http.StatusForbidden, errors.New(catalogScopeMessage))
		return
	case errors.Is(err, hardcover.ErrImportConflict):
		writeError(w, http.StatusConflict, fmt.Errorf("Hardcover added this somewhere else than expected, so nothing was matched. Check the book on hardcover.app. (%v)", err))
		return
	case errors.Is(err, hardcover.ErrImportFailed):
		writeError(w, http.StatusBadGateway, fmt.Errorf("Hardcover couldn't import it from Audible. (%v)", err))
		return
	case err != nil:
		writeError(w, http.StatusBadGateway, err)
		return
	}
	if res.Pending {
		// Return the anchor so Check again checks against the same book.
		pending := audibleImportResponse{Status: "pending"}
		if req.HardcoverBookID != nil {
			pending.HardcoverBookID = *req.HardcoverBookID
		}
		writeJSON(w, http.StatusAccepted, pending)
		return
	}

	bookID := res.BookID
	updated := *bs
	if updated.Unmatched || updated.HardcoverBookID == nil || *updated.HardcoverBookID != bookID {
		// A new match: clear the status so the next sync writes it, as a
		// manual match does (see handleAPIResolve).
		updated.Status = ""
	}
	updated.HardcoverBookID = &bookID
	updated.Unmatched = false
	updated.NotifiedUnmatched = false
	if err := s.store.Upsert(updated); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	editionID := res.EditionID
	if err := s.store.SetEdition(state.EditionRecord{
		ASIN: req.ASIN, BookID: bookID, EditionID: &editionID, Audiobook: true, ASINLinked: res.Linked,
		Slug: res.Slug, Title: bs.Title, Author: bs.Author, CoverURL: bs.CoverURL,
		// Imported: another press couldn't do more, even when Hardcover
		// didn't link the ASIN, so the book leaves the Editions page.
		Dismissed: true,
	}); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, audibleImportResponse{Status: "added", HardcoverBookID: bookID, EditionID: editionID, Slug: res.Slug, Linked: res.Linked})
}
