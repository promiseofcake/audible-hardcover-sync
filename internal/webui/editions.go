package webui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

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
	if s.testImporter != nil {
		return s.testImporter, nil
	}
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
	pending, err := s.store.PendingImportASINs()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	out := make([]missingEditionDTO, 0, len(recs))
	for _, rec := range recs {
		out = append(out, missingEditionDTO{
			ASIN: rec.ASIN, Title: rec.Title, Author: rec.Author, CoverURL: rec.CoverURL,
			HardcoverBookID: rec.BookID, Slug: rec.Slug, HasAudiobook: rec.Audiobook,
			ImportPending: pending[rec.ASIN],
		})
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleDismissEdition(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err)
		return
	}
	asin := r.PathValue("asin")
	release, busy := s.claimBook(asin, "dismiss")
	if busy != "" {
		writeError(w, http.StatusConflict, busyError(busy))
		return
	}
	defer release()
	if err := s.store.DismissEdition(asin); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if _, err := s.store.CancelQueuedImport(asin); err != nil {
		slog.Error("cancel queued import", "asin", asin, "error", err)
	}
	w.WriteHeader(http.StatusNoContent)
}

type audibleImportRequest struct {
	ASIN string `json:"asin"`
	// HardcoverBookID, when set, must be the book's current match: the
	// server picks the book, and refuses a request that names another.
	HardcoverBookID *int64 `json:"hardcoverBookId"`
}

// matchState is a book's match when an import was asked for. The import
// runs only if the book is still matched the same way when its turn comes.
type matchState struct {
	matched bool
	bookID  int64
}

func (s *Server) currentMatch(asin string) (matchState, error) {
	bs, err := s.store.Get(asin)
	if err != nil || bs == nil || bs.Unmatched || bs.HardcoverBookID == nil {
		return matchState{}, err
	}
	return matchState{matched: true, bookID: *bs.HardcoverBookID}, nil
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

// claimBook marks asin as busy with what (an import, a manual match, a
// Not wanted, a dismiss), so two of these can't run on one book at once.
// It returns what already holds the book, "" when the claim worked.
func (s *Server) claimBook(asin, what string) (release func(), busy string) {
	if v, held := s.bookOps.LoadOrStore(asin, what); held {
		return func() {}, v.(string)
	}
	return func() { s.bookOps.Delete(asin) }, ""
}

func busyError(what string) error {
	if what == "import" {
		return errors.New("this book is being added to Hardcover: try again when that finishes")
	}
	return errors.New("this book is being changed: try again in a moment")
}

// pendingReconcileAge is how long a pending import may report nothing
// before a check looks for the audiobook itself and, finding none, lets
// the user start over.
var pendingReconcileAge = 10 * time.Minute

// apiError is a handler outcome with a status code and a message.
type apiError struct {
	status int
	err    error
	// retry means Hardcover couldn't be reached or didn't confirm, so the
	// queue tries again (a pending import is then only checked).
	retry bool
}

func (e *apiError) Error() string { return e.err.Error() }

func fail(status int, format string, args ...any) *apiError {
	return &apiError{status: status, err: fmt.Errorf(format, args...)}
}

// failRetry is fail for an outcome worth trying again.
func failRetry(status int, format string, args ...any) *apiError {
	e := fail(status, format, args...)
	e.retry = true
	return e
}

// decodeJSONBody decodes one small JSON object from an application/json
// request, and nothing after it.
func decodeJSONBody(w http.ResponseWriter, r *http.Request, v any) *apiError {
	return decodeJSONBodyUpTo(w, r, v, 4096)
}

// decodeJSONBodyUpTo is decodeJSONBody for a body of up to limit bytes.
func decodeJSONBodyUpTo(w http.ResponseWriter, r *http.Request, v any, limit int64) *apiError {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		// A JSON content type can't be sent by a plain cross-site form or
		// fetch without a preflight this server never answers.
		return fail(http.StatusUnsupportedMediaType, "send the request as application/json")
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	if err := dec.Decode(v); err != nil {
		return fail(http.StatusBadRequest, "invalid request body")
	}
	if dec.Decode(&struct{}{}) != io.EOF {
		return fail(http.StatusBadRequest, "invalid request body: one JSON object only")
	}
	return nil
}

// logImportOutcome logs an import that failed or landed elsewhere, which
// the browser alone would otherwise know about.
func logImportOutcome(it state.ImportItem) {
	switch it.Status {
	case state.ImportFailed:
		slog.Warn("audible import failed", "asin", it.ASIN, "attempts", it.Attempts, "reason", it.Message)
	case state.ImportElsewhere:
		slog.Warn("audible import landed on another book", "asin", it.ASIN, "hardcover_book_id", it.ResultBookID, "slug", it.Slug)
	}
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
			if err := s.store.ClearPendingImport(req.ASIN); err != nil {
				return 0, fail(http.StatusInternalServerError, "%v", err)
			}
			pending = nil
		}
	case req.HardcoverBookID != nil:
		return 0, fail(http.StatusBadRequest, "pick this book's match on Needs you first, or add it without choosing a book")
	case pending != nil:
		target = pending.BookID // the book the import started with, or none
	default:
		imp, err := s.importer()
		if err != nil {
			return 0, fail(http.StatusServiceUnavailable, "%v", err)
		}
		if target, err = existingBook(ctx, imp, *bs); err != nil {
			return 0, failRetry(http.StatusBadGateway, "couldn't check Hardcover for this book before adding it: %v", err)
		}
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
		if err == nil && res.Pending && time.Since(pending.StartedAt) > pendingReconcileAge {
			// Still nothing after a long while: the import may never have
			// reached Hardcover. Look for the audiobook, read-only, and if
			// it isn't there let the user start over.
			found, ok, ferr := imp.FindAudibleEdition(ctx, req.ASIN, target)
			switch {
			case ferr != nil:
				err = ferr
			case ok:
				res = found
			default:
				if err := s.store.ClearPendingImport(req.ASIN); err != nil {
					return 0, fail(http.StatusInternalServerError, "%v", err)
				}
				return 0, fail(http.StatusConflict, "Hardcover has no record of that import finishing, so nothing was matched: press Add to try again")
			}
		}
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
			return 0, failRetry(http.StatusBadGateway, "couldn't check Hardcover for this audiobook: %v", err)
		}
		if !found {
			return http.StatusOK, elsewhereResponse(conflict.BookID, conflict.Slug, true)
		}
	default:
		// Record the import and its anchor before writing to Hardcover:
		// if anything after the mutation fails, or the app restarts, the
		// next press checks where it stands instead of importing again.
		if err := s.store.SetPendingImport(req.ASIN, target); err != nil {
			return 0, fail(http.StatusInternalServerError, "%v", err)
		}
		res, err = imp.ImportAudible(ctx, req.ASIN, target)
	}
	var landed *hardcover.ImportConflict
	switch {
	case errors.Is(err, hardcover.ErrInsufficientScope):
		// Hardcover refused the mutation: nothing was imported.
		if err := s.store.ClearPendingImport(req.ASIN); err != nil {
			return 0, fail(http.StatusInternalServerError, "%v", err)
		}
		return 0, fail(http.StatusForbidden, "%s", catalogScopeMessage)
	case errors.As(err, &landed):
		rec := state.ImportConflict{ASIN: req.ASIN, Slug: landed.Slug, Reason: landed.Reason}
		if landed.BookID != 0 {
			rec.BookID = &landed.BookID
		}
		if landed.EditionID != 0 {
			rec.EditionID = &landed.EditionID
		}
		if err := s.store.RecordImportConflict(rec); err != nil {
			return 0, fail(http.StatusInternalServerError, "%v", err)
		}
		return http.StatusOK, elsewhereResponse(rec.BookID, rec.Slug, false)
	case errors.Is(err, hardcover.ErrImportConflict):
		if err := s.store.ClearPendingImport(req.ASIN); err != nil {
			return 0, fail(http.StatusInternalServerError, "%v", err)
		}
		return 0, fail(http.StatusConflict, "Hardcover added this somewhere else than expected, so nothing was matched. Check the book on hardcover.app. (%v)", err)
	case errors.Is(err, hardcover.ErrImportFailed):
		if err := s.store.ClearPendingImport(req.ASIN); err != nil {
			return 0, fail(http.StatusInternalServerError, "%v", err)
		}
		return 0, fail(http.StatusBadGateway, "Hardcover couldn't import it from Audible. (%v)", err)
	case err != nil:
		// The import may or may not have reached Hardcover. It stays
		// pending, so the next press only checks.
		return 0, failRetry(http.StatusBadGateway, "couldn't confirm the import with Hardcover, so it may have gone through: it will be checked again, without importing again (%v)", err)
	}
	if res.Pending {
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
		return 0, fail(http.StatusConflict, "Hardcover added the audiobook, but this book's match changed meanwhile, so it wasn't saved: check Needs you")
	}
	if err != nil {
		return 0, fail(http.StatusInternalServerError, "%v", err)
	}
	return http.StatusOK, audibleImportResponse{Status: "added", HardcoverBookID: res.BookID, EditionID: editionID, Slug: res.Slug, Linked: res.Linked}
}
