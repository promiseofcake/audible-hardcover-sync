package webui

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/kbuechl/audible-hardcover-sync/internal/app"
	"github.com/kbuechl/audible-hardcover-sync/internal/hardcover"
	"github.com/kbuechl/audible-hardcover-sync/internal/state"
)

// Fix editions. Books synced before the app knew which audiobook edition
// carries the Audible ASIN may sit on a print or ebook edition on the
// user's Hardcover shelf. Fix editions lists them, and moves the ones the
// user confirms onto the linked audiobook edition: the entry, and the
// reads that were on the old edition. It changes only the user's own
// library entries, never Hardcover's catalog, and each move can be put
// back. The moves run one at a time on the import queue's worker.

// EditionFixer is the part of the Hardcover client Fix editions uses.
type EditionFixer interface {
	app.EditionMover
	FetchUserBooks(ctx context.Context) (map[int64]hardcover.UserBook, error)
}

func (s *Server) fixer() (EditionFixer, error) {
	if s.testFixer != nil {
		return s.testFixer, nil
	}
	if s.svc != nil {
		if hc := s.svc.Hardcover(); hc != nil {
			return hc, nil
		}
		return nil, errors.New("Hardcover isn't connected: add your API token in Settings")
	}
	if f, ok := s.hc.(EditionFixer); ok {
		return f, nil
	}
	return nil, errors.New("Hardcover isn't connected")
}

func sameEdition(a, b *int64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// editionFixDTO is one book Fix editions would move, or has moved.
type editionFixDTO struct {
	ASIN       string `json:"asin"`
	Title      string `json:"title"`
	Author     string `json:"author"`
	UserBookID int64  `json:"userBookId"`
	// FromEditionID is the entry's edition now (omitted: none); FromAudiobook
	// says whether that is an audiobook edition too.
	FromEditionID *int64 `json:"fromEditionId"`
	FromAudiobook bool   `json:"fromAudiobook"`
	ToEditionID   int64  `json:"toEditionId"`
	// Created says the app added the entry; false means it was on the
	// user's shelf before.
	Created bool   `json:"created"`
	Slug    string `json:"slug,omitempty"`
	Status  string `json:"status,omitempty"`
	Message string `json:"message,omitempty"`
}

type editionFixPreview struct {
	Books []editionFixDTO `json:"books"`
	// OwnHidden counts books from the user's own entries left out because
	// the preview was asked for without them.
	OwnHidden int `json:"ownHidden"`
}

// editionFixPreview finds the books whose Hardcover entry isn't on the
// audiobook edition linked to their ASIN. It reads the user's library from
// Hardcover once.
func (s *Server) editionFixPreview(ctx context.Context, includeOwn bool) (editionFixPreview, error) {
	cands, err := s.store.EditionFixCandidates()
	if err != nil {
		return editionFixPreview{}, err
	}
	out := editionFixPreview{Books: []editionFixDTO{}}
	if len(cands) == 0 {
		return out, nil
	}
	f, err := s.fixer()
	if err != nil {
		return editionFixPreview{}, err
	}
	library, err := f.FetchUserBooks(ctx)
	if err != nil {
		return editionFixPreview{}, fmt.Errorf("couldn't read your Hardcover library: %w", err)
	}
	for _, c := range cands {
		if c.NotWanted || c.FixStatus == state.FixQueued || c.FixStatus == state.FixRunning {
			continue
		}
		ub, ok := library[c.BookID]
		if !ok || (ub.EditionID != nil && *ub.EditionID == c.EditionID) {
			continue
		}
		if !c.Created && !includeOwn {
			out.OwnHidden++
			continue
		}
		out.Books = append(out.Books, editionFixDTO{
			ASIN: c.ASIN, Title: c.Title, Author: c.Author, UserBookID: ub.ID,
			FromEditionID: ub.EditionID, FromAudiobook: ub.Audiobook, ToEditionID: c.EditionID,
			Created: c.Created, Slug: c.Slug,
		})
	}
	return out, nil
}

func (s *Server) handleEditionFixPreview(w http.ResponseWriter, r *http.Request) {
	p, err := s.editionFixPreview(r.Context(), r.URL.Query().Get("own") == "1")
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

type editionFixRequest struct {
	Books []struct {
		ASIN          string `json:"asin"`
		UserBookID    int64  `json:"userBookId"`
		FromEditionID *int64 `json:"fromEditionId"`
		ToEditionID   int64  `json:"toEditionId"`
	} `json:"books"`
}

type editionFixResponse struct {
	Added   int `json:"added"`
	Skipped int `json:"skipped"`
}

// handleQueueEditionFixes queues the moves the user confirmed from the
// preview, and only those: each must still be needed, from the same
// edition to the same one, or it is skipped.
func (s *Server) handleQueueEditionFixes(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err)
		return
	}
	var req editionFixRequest
	if e := decodeJSONBodyUpTo(w, r, &req, 256<<10); e != nil {
		writeError(w, e.status, e.err)
		return
	}
	if len(req.Books) == 0 {
		writeError(w, http.StatusBadRequest, errors.New("choose at least one book"))
		return
	}
	if len(req.Books) > maxAddMissing {
		writeError(w, http.StatusBadRequest, fmt.Errorf("choose at most %d books", maxAddMissing))
		return
	}
	p, err := s.editionFixPreview(r.Context(), true)
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	now := map[string]editionFixDTO{}
	for _, b := range p.Books {
		now[b.ASIN] = b
	}
	var fixes []state.EditionFix
	var out editionFixResponse
	seen := map[string]bool{}
	for _, b := range req.Books {
		c, ok := now[b.ASIN]
		if !ok || seen[b.ASIN] || c.UserBookID != b.UserBookID || c.ToEditionID != b.ToEditionID || !sameEdition(c.FromEditionID, b.FromEditionID) {
			out.Skipped++
			continue
		}
		seen[b.ASIN] = true
		fixes = append(fixes, state.EditionFix{
			ASIN: c.ASIN, Title: c.Title, Author: c.Author, UserBookID: c.UserBookID,
			FromEditionID: c.FromEditionID, ToEditionID: c.ToEditionID, Created: c.Created,
		})
	}
	added, err := s.store.QueueEditionFixes(fixes)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	out.Added = added
	out.Skipped += len(fixes) - added
	if added > 0 {
		s.wakeImportQueue()
	}
	writeJSON(w, http.StatusOK, out)
}

type editionFixesDTO struct {
	Items    []editionFixDTO `json:"items"`
	Queued   int             `json:"queued"`
	Running  int             `json:"running"`
	Done     int             `json:"done"`
	Skipped  int             `json:"skipped"`
	Failed   int             `json:"failed"`
	Restored int             `json:"restored"`
}

func (s *Server) handleEditionFixes(w http.ResponseWriter, r *http.Request) {
	fixes, err := s.store.EditionFixes()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	out := editionFixesDTO{Items: make([]editionFixDTO, 0, len(fixes))}
	for _, f := range fixes {
		out.Items = append(out.Items, editionFixDTO{
			ASIN: f.ASIN, Title: f.Title, Author: f.Author, UserBookID: f.UserBookID,
			FromEditionID: f.FromEditionID, ToEditionID: f.ToEditionID, Created: f.Created,
			Status: f.Status, Message: f.Message,
		})
		switch f.Status {
		case state.FixQueued:
			out.Queued++
		case state.FixRunning:
			out.Running++
		case state.FixDone:
			out.Done++
		case state.FixSkipped:
			out.Skipped++
		case state.FixFailed:
			out.Failed++
		case state.FixRestored:
			out.Restored++
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleCancelEditionFixes(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err)
		return
	}
	n, err := s.store.CancelEditionFixes()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"cancelled": n})
}

func (s *Server) handleClearEditionFixes(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err)
		return
	}
	if err := s.store.ClearFinishedEditionFixes(); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// exclusive runs fn while no sync runs, waiting out a sync however long it
// takes, until ctx ends.
func (s *Server) exclusive(ctx context.Context, fn func() error) error {
	if s.svc == nil {
		return fn()
	}
	for {
		err := s.svc.Exclusive(ctx, fn)
		if errors.Is(err, app.ErrSyncRunning) && ctx.Err() == nil {
			continue
		}
		return err
	}
}

// runNextEditionFix runs the next queued move and reports whether there
// was one.
func (s *Server) runNextEditionFix(ctx context.Context) bool {
	f, err := s.store.NextEditionFix()
	if err != nil {
		slog.Error("read edition fixes", "error", err)
		return false
	}
	if f == nil {
		return false
	}
	finish := func(status, message string, moved []int64) {
		saveQueue(f.ASIN, "record edition fix", func() error { return s.store.FinishEditionFix(f.ASIN, status, message, moved) })
		if status == state.FixFailed {
			slog.Warn("edition fix failed", "asin", f.ASIN, "reason", message)
		}
	}
	err = s.exclusive(ctx, func() error {
		release, busy := s.claimBook(f.ASIN, "edition")
		if busy != "" {
			finish(state.FixFailed, "Left alone while the book was being changed: try Fix editions again", nil)
			return nil
		}
		defer release()
		status, message, moved := s.moveEdition(hardcover.WithBackground(ctx), *f)
		if moved != nil {
			// The entry moved: log it before anything else, so it can be
			// put back even if recording the outcome fails.
			saveQueue(f.ASIN, "log edition fix", func() error { return s.logEditionFix(*f, moved) })
		}
		finish(status, message, moved)
		return nil
	})
	if err != nil && ctx.Err() == nil {
		finish(state.FixFailed, err.Error(), nil)
	}
	return true
}

// moveEdition moves one entry, and its reads on the old edition, to the
// audiobook edition, if the entry is still as the user saw it.
func (s *Server) moveEdition(ctx context.Context, f state.EditionFix) (status, message string, moved []int64) {
	rb, err := s.store.ReviewBook(f.ASIN)
	if err != nil {
		return state.FixQueued, "Couldn't read this book's Sync or Not wanted choice; trying again shortly", nil
	}
	if rb != nil && rb.Decision == state.DecisionNotWanted {
		return state.FixSkipped, "Left alone: the book is marked Not wanted", nil
	}
	fx, err := s.fixer()
	if err != nil {
		return state.FixFailed, err.Error(), nil
	}
	ed, reads, found, err := fx.EntryEditions(ctx, f.UserBookID)
	switch {
	case err != nil:
		return state.FixFailed, fmt.Sprintf("Couldn't read the book from Hardcover: %v", err), nil
	case !found:
		return state.FixSkipped, "Left alone: the book isn't on your Hardcover shelf any more", nil
	case ed != nil && *ed == f.ToEditionID:
		return state.FixDone, "Already on the audiobook edition", nil
	case !sameEdition(ed, f.FromEditionID):
		return state.FixSkipped, "Left alone: its edition changed on Hardcover since you looked", nil
	}
	if err := fx.SetEntryEdition(ctx, f.UserBookID, f.ToEditionID); err != nil {
		return state.FixFailed, fmt.Sprintf("Hardcover didn't change the edition: %v", err), nil
	}
	moved = []int64{}
	for _, r := range reads {
		if r.EditionID == nil || f.FromEditionID == nil || *r.EditionID != *f.FromEditionID {
			continue // a read the user put on another edition stays there
		}
		if err := fx.SetReadEdition(ctx, r.ID, f.ToEditionID); err != nil {
			return state.FixDone, fmt.Sprintf("Moved to the audiobook edition, but %d of its reads couldn't be moved: %v", countFrom(reads, f.FromEditionID)-len(moved), err), moved
		}
		moved = append(moved, r.ID)
	}
	return state.FixDone, "Moved to the audiobook edition", moved
}

// logEditionFix records a move so Put back, and Remove, can undo it.
func (s *Server) logEditionFix(f state.EditionFix, moved []int64) error {
	act := state.SyncAction{
		ASIN: f.ASIN, Kind: state.ActionEditionFixed, UserBookID: f.UserBookID,
		SetEditionID: f.ToEditionID, CreatedReadIDs: moved,
	}
	if f.FromEditionID != nil {
		act.PrevEditionID = *f.FromEditionID
	}
	if err := s.store.ClearActionKind(f.ASIN, state.ActionEditionFixed); err != nil {
		return err
	}
	return s.store.RecordAction(act)
}

func countFrom(reads []hardcover.ReadEdition, from *int64) int {
	n := 0
	for _, r := range reads {
		if r.EditionID != nil && from != nil && *r.EditionID == *from {
			n++
		}
	}
	return n
}

// handlePutBackEdition moves a fixed book back to the edition it had, if
// it is still on the audiobook edition the fix set.
func (s *Server) handlePutBackEdition(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err)
		return
	}
	asin := r.PathValue("asin")
	f, err := s.store.EditionFixFor(asin)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if f == nil || f.Status != state.FixDone {
		writeError(w, http.StatusConflict, errors.New("this book hasn't been moved, so there's nothing to put back"))
		return
	}
	if f.FromEditionID == nil {
		writeError(w, http.StatusConflict, errors.New("this book had no edition before the move, so there's none to put back"))
		return
	}
	fx, err := s.fixer()
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, err)
		return
	}
	var outcome *apiError
	run := func() error {
		release, busy := s.claimBook(asin, "edition")
		if busy != "" {
			outcome = fail(http.StatusConflict, "%v", busyError(busy))
			return nil
		}
		defer release()
		act := state.SyncAction{ASIN: asin, Kind: state.ActionEditionFixed, UserBookID: f.UserBookID,
			PrevEditionID: *f.FromEditionID, SetEditionID: f.ToEditionID, CreatedReadIDs: f.MovedReadIDs}
		if err := app.UndoEditionFix(r.Context(), fx, act); errors.Is(err, app.ErrEditionChanged) {
			outcome = fail(http.StatusConflict, "%v", err)
			return nil
		} else if err != nil {
			outcome = fail(http.StatusBadGateway, "Hardcover didn't put the book back: %v", err)
			return nil
		}
		if err := s.store.ClearActionKind(asin, state.ActionEditionFixed); err != nil {
			outcome = fail(http.StatusInternalServerError, "%v", err)
			return nil
		}
		if err := s.store.FinishEditionFix(asin, state.FixRestored, "Put back on its earlier edition", nil); err != nil {
			outcome = fail(http.StatusInternalServerError, "%v", err)
		}
		return nil
	}
	if s.svc == nil {
		run()
	} else if err := s.svc.Exclusive(r.Context(), run); errors.Is(err, app.ErrSyncRunning) {
		writeError(w, http.StatusConflict, errors.New("a sync is running: try again when it finishes"))
		return
	} else if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if outcome != nil {
		writeError(w, outcome.status, outcome.err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
