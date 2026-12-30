package webui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/kbuechl/audible-hardcover-sync/internal/app"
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
	// FindAudibleEdition looks, read-only, for an audiobook edition of the
	// ASIN, on bookID when set.
	FindAudibleEdition(ctx context.Context, asin string, bookID *int64) (hardcover.AudibleImport, bool, error)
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
	// ImportPending means an import started and Hardcover was still
	// fetching it; the UI offers Check again.
	ImportPending bool `json:"importPending,omitempty"`
}

func (s *Server) handleMissingEditions(w http.ResponseWriter, r *http.Request) {
	recs, err := s.store.ListMissingAudio()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	out := make([]missingEditionDTO, 0, len(recs))
	for _, rec := range recs {
		pending, err := s.store.PendingImport(rec.ASIN)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		out = append(out, missingEditionDTO{
			ASIN: rec.ASIN, Title: rec.Title, Author: rec.Author, CoverURL: rec.CoverURL,
			HardcoverBookID: rec.BookID, Slug: rec.Slug, HasAudiobook: rec.Audiobook,
			ImportPending: pending != nil,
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
	// HardcoverBookID, when set, must be the book's current match: the
	// server picks the book, and refuses a request that names another.
	HardcoverBookID *int64 `json:"hardcoverBookId"`
	// Check only reads where a pending import stands.
	Check bool `json:"check"`
}

type audibleImportResponse struct {
	// "added", "pending", or "elsewhere" when Hardcover put the import
	// somewhere other than an audiobook edition of the right book; then
	// HardcoverBookID and Slug say where, when known, and Message says what
	// happened.
	Status          string `json:"status"`
	Message         string `json:"message,omitempty"`
	HardcoverBookID int64  `json:"hardcoverBookId,omitempty"`
	EditionID       int64  `json:"editionId,omitempty"`
	Slug            string `json:"slug,omitempty"`
	// Linked is false when Hardcover reused an edition without linking the
	// ASIN to it; the match is still saved.
	Linked bool `json:"linked"`
}

// elsewhereResponse says that Hardcover put the import on another book or
// a non-audio edition, where, and that nothing was matched. again is true
// when this is a later press, which only looked.
func elsewhereResponse(bookID *int64, slug string, again bool) audibleImportResponse {
	out := audibleImportResponse{Status: "elsewhere", Slug: slug}
	if bookID != nil {
		out.HardcoverBookID = *bookID
	}
	switch {
	case again:
		out.Message = "Hardcover still has no audiobook edition for this ASIN. The earlier import landed on another book, so I didn't import it again. Fix it on hardcover.app, then press this again to check."
	default:
		out.Message = "Hardcover put this on another book instead of adding the audiobook, so nothing was matched. Check that book on hardcover.app: it may hold a wrong edition. Pressing this again only checks; it doesn't import again."
	}
	return out
}

// existingBook looks for exactly one Hardcover book with the same title
// (see matcher.TitlesMatch) and author as bs, so an import without a chosen book adds the audiobook
// edition there instead of creating a duplicate book. It returns nil when
// there is none, or more than one.
func existingBook(ctx context.Context, imp AudibleImporter, bs state.BookState) (*int64, error) {
	author := matcher.NormalizeAuthor(bs.Author)
	if matcher.NormalizeTitle(bs.Title) == "" || author == "" {
		// Without an author a lone title match proves nothing.
		return nil, nil
	}
	results, err := imp.SearchBooks(ctx, strings.TrimSpace(bs.Title+" "+bs.Author), 10)
	if err != nil {
		return nil, err
	}
	var found []int64
	for _, r := range results {
		if !matcher.TitlesMatch(bs.Title, r.Title) {
			continue
		}
		if !slices.ContainsFunc(r.AuthorNames, func(a string) bool { return matcher.NormalizeAuthor(a) == author }) {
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

// importJob is one Audible import or check running in the background. An
// import can take longer than a reverse proxy waits (Hardcover's import, a
// sync to wait out, rate limiting), so it runs detached from the request:
// the request waits up to importJobWait and otherwise answers "pending",
// and the browser checks again for the outcome.
type importJob struct {
	done       chan struct{}
	status     int
	body       any
	finishedAt time.Time
}

// importJobWait is how long a request waits for its job before answering
// "pending"; importJobLimit bounds a job; importOutcomeTTL is how long a
// finished job's outcome waits for the browser to collect it.
var (
	importJobWait    = 15 * time.Second
	importJobLimit   = 5 * time.Minute
	importOutcomeTTL = 10 * time.Minute
)

// apiError is a handler outcome with a status code and a message.
type apiError struct {
	status int
	err    error
}

func (e *apiError) Error() string { return e.err.Error() }

func fail(status int, format string, args ...any) *apiError {
	return &apiError{status: status, err: fmt.Errorf(format, args...)}
}

// decodeJSONBody decodes one small JSON object from an application/json
// request, and nothing after it.
func decodeJSONBody(w http.ResponseWriter, r *http.Request, v any) *apiError {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		// A JSON content type can't be sent by a plain cross-site form or
		// fetch without a preflight this server never answers.
		return fail(http.StatusUnsupportedMediaType, "send the request as application/json")
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	if err := dec.Decode(v); err != nil {
		return fail(http.StatusBadRequest, "invalid request body")
	}
	if dec.Decode(&struct{}{}) != io.EOF {
		return fail(http.StatusBadRequest, "invalid request body: one JSON object only")
	}
	return nil
}

// handleAudibleImport imports a book from the user's Audible library into
// Hardcover's catalog and matches the book to the result. The Hardcover
// book it adds the edition to always comes from the server: the book's
// current match, or for an unmatched book the one Hardcover book with the
// same title and author. A pending import is checked, not submitted again,
// against the book it started with. While it runs no sync can start, so
// neither overwrites the other.
func (s *Server) handleAudibleImport(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err)
		return
	}
	var req audibleImportRequest
	if e := decodeJSONBody(w, r, &req); e != nil {
		writeError(w, e.status, e.err)
		return
	}
	req.ASIN = strings.TrimSpace(req.ASIN)
	if req.ASIN == "" {
		writeError(w, http.StatusBadRequest, errors.New("asin is required"))
		return
	}
	job := &importJob{done: make(chan struct{})}
	if v, running := s.importJobs.LoadOrStore(req.ASIN, job); running {
		prev := v.(*importJob)
		select {
		case <-prev.done:
			s.importJobs.CompareAndDelete(req.ASIN, prev)
			if time.Since(prev.finishedAt) < importOutcomeTTL {
				writeImportOutcome(w, prev)
				return
			}
			// Too old to be the answer the browser is waiting for: start over.
			if v, running = s.importJobs.LoadOrStore(req.ASIN, job); running {
				writeJSON(w, http.StatusAccepted, audibleImportResponse{Status: "pending"})
				return
			}
		default:
			// The first request's import is still running: never start a
			// second one.
			writeJSON(w, http.StatusAccepted, audibleImportResponse{Status: "pending"})
			return
		}
	}

	base := s.syncCtx
	if base == nil {
		base = context.Background()
	}
	go func() {
		ctx, cancel := context.WithTimeout(base, importJobLimit)
		defer cancel()
		defer func() {
			job.finishedAt = time.Now()
			close(job.done)
		}()
		run := func() error {
			job.status, job.body = s.importAudible(ctx, req)
			return nil
		}
		if s.svc == nil {
			run()
			return
		}
		if err := s.svc.Exclusive(ctx, run); errors.Is(err, app.ErrSyncRunning) {
			job.body = fail(http.StatusConflict, "a sync has been running for a while: try again when it finishes")
		} else if err != nil {
			job.body = fail(http.StatusInternalServerError, "%v", err)
		}
	}()

	timer := time.NewTimer(importJobWait)
	defer timer.Stop()
	select {
	case <-job.done:
		s.importJobs.CompareAndDelete(req.ASIN, job)
		writeImportOutcome(w, job)
	case <-timer.C:
		writeJSON(w, http.StatusAccepted, audibleImportResponse{Status: "pending"})
	case <-r.Context().Done():
		// The job carries on; the browser collects its outcome on a check.
	}
}

func writeImportOutcome(w http.ResponseWriter, job *importJob) {
	if e, ok := job.body.(*apiError); ok {
		writeError(w, e.status, e.err)
		return
	}
	writeJSON(w, job.status, job.body)
}

func (s *Server) importAudible(ctx context.Context, req audibleImportRequest) (int, any) {
	// Only books from the user's own Audible library can be imported.
	bs, err := s.store.Get(req.ASIN)
	if err != nil {
		return 0, fail(http.StatusInternalServerError, "%v", err)
	}
	if bs == nil {
		return 0, fail(http.StatusNotFound, "%s isn't in your synced Audible library", req.ASIN)
	}
	matched := !bs.Unmatched && bs.HardcoverBookID != nil

	rec, err := s.store.Edition(req.ASIN)
	if err != nil {
		return 0, fail(http.StatusInternalServerError, "%v", err)
	}
	if matched && rec != nil && rec.Imported && rec.BookID == *bs.HardcoverBookID {
		// Imported already: say so without writing to Hardcover again.
		res := audibleImportResponse{Status: "added", HardcoverBookID: rec.BookID, Slug: rec.Slug, Linked: rec.ASINLinked}
		if rec.EditionID != nil {
			res.EditionID = *rec.EditionID
		}
		return http.StatusOK, res
	}

	pending, err := s.store.PendingImport(req.ASIN)
	if err != nil {
		return 0, fail(http.StatusInternalServerError, "%v", err)
	}
	var target *int64
	switch {
	case matched:
		target = bs.HardcoverBookID
		if req.HardcoverBookID != nil && *req.HardcoverBookID != *target {
			return 0, fail(http.StatusConflict, "this book is matched to another Hardcover book now: reload the page")
		}
		if pending != nil && (pending.BookID == nil || *pending.BookID != *target) {
			// Started before the book was matched again: forget it.
			s.store.ClearPendingImport(req.ASIN)
			pending = nil
		}
	case req.HardcoverBookID != nil:
		return 0, fail(http.StatusBadRequest, "pick this book's match on Matches first, or add it without choosing a book")
	case pending != nil:
		target = pending.BookID // the book the import started with, or none
	case req.Check:
		// Nothing to check: the import isn't pending.
	default:
		imp, err := s.importer()
		if err != nil {
			return 0, fail(http.StatusServiceUnavailable, "%v", err)
		}
		if target, err = existingBook(ctx, imp, *bs); err != nil {
			return 0, fail(http.StatusBadGateway, "couldn't check Hardcover for this book before adding it: %v", err)
		}
	}
	if req.Check && pending == nil {
		return 0, fail(http.StatusConflict, "no import is waiting for this book: press Add again")
	}

	imp, err := s.importer()
	if err != nil {
		return 0, fail(http.StatusServiceUnavailable, "%v", err)
	}
	conflict, err := s.store.ImportConflictFor(req.ASIN)
	if err != nil {
		return 0, fail(http.StatusInternalServerError, "%v", err)
	}
	var res hardcover.AudibleImport
	switch {
	case pending != nil:
		// Never submit twice: a pending import is only checked.
		res, err = imp.CheckAudibleImport(ctx, req.ASIN, target)
	case conflict != nil:
		// An earlier import landed somewhere else. Don't import again: look,
		// read-only, for the audiobook in case it has been fixed since.
		var where *int64
		if matched {
			where = target
		}
		var found bool
		res, found, err = imp.FindAudibleEdition(ctx, req.ASIN, where)
		if err != nil {
			return 0, fail(http.StatusBadGateway, "couldn't check Hardcover for this audiobook: %v", err)
		}
		if !found {
			return http.StatusOK, elsewhereResponse(conflict.BookID, conflict.Slug, true)
		}
	default:
		res, err = imp.ImportAudible(ctx, req.ASIN, target)
	}
	var landed *hardcover.ImportConflict
	switch {
	case errors.Is(err, hardcover.ErrInsufficientScope):
		return 0, fail(http.StatusForbidden, "%s", catalogScopeMessage)
	case errors.As(err, &landed):
		s.store.ClearPendingImport(req.ASIN)
		rec := state.ImportConflict{ASIN: req.ASIN, Slug: landed.Slug, Reason: landed.Reason}
		if landed.BookID != 0 {
			rec.BookID = &landed.BookID
		}
		if landed.EditionID != 0 {
			rec.EditionID = &landed.EditionID
		}
		if err := s.store.SetImportConflict(rec); err != nil {
			return 0, fail(http.StatusInternalServerError, "%v", err)
		}
		return http.StatusOK, elsewhereResponse(rec.BookID, rec.Slug, false)
	case errors.Is(err, hardcover.ErrImportConflict):
		s.store.ClearPendingImport(req.ASIN)
		return 0, fail(http.StatusConflict, "Hardcover added this somewhere else than expected, so nothing was matched. Check the book on hardcover.app. (%v)", err)
	case errors.Is(err, hardcover.ErrImportFailed):
		s.store.ClearPendingImport(req.ASIN)
		return 0, fail(http.StatusBadGateway, "Hardcover couldn't import it from Audible. (%v)", err)
	case err != nil:
		return 0, fail(http.StatusBadGateway, "%v", err)
	}
	if res.Pending {
		if err := s.store.SetPendingImport(req.ASIN, target); err != nil {
			return 0, fail(http.StatusInternalServerError, "%v", err)
		}
		out := audibleImportResponse{Status: "pending"}
		if target != nil {
			out.HardcoverBookID = *target
		}
		return http.StatusAccepted, out
	}

	editionID := res.EditionID
	clearStatus := !matched || *bs.HardcoverBookID != res.BookID
	err = s.store.MatchImported(req.ASIN, bs.HardcoverBookID, res.BookID, clearStatus, state.EditionRecord{
		EditionID: &editionID, Audiobook: true, ASINLinked: res.Linked, Imported: true,
		Slug: res.Slug, Title: bs.Title, Author: bs.Author, CoverURL: bs.CoverURL,
	})
	if errors.Is(err, state.ErrMatchChanged) {
		return 0, fail(http.StatusConflict, "Hardcover added the audiobook, but this book's match changed meanwhile, so it wasn't saved: check Matches")
	}
	if err != nil {
		return 0, fail(http.StatusInternalServerError, "%v", err)
	}
	return http.StatusOK, audibleImportResponse{Status: "added", HardcoverBookID: res.BookID, EditionID: editionID, Slug: res.Slug, Linked: res.Linked}
}
