package webui

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"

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

// maxEditionFixBatch caps the books one confirm can move. The page moves
// a larger list in batches of this size, each confirmed on its own; at
// about 110 bytes a book, a full batch stays well inside the 256 KiB the
// request may carry.
const maxEditionFixBatch = 1000

// editionFixDTO is one book Fix editions would move, or has moved.
type editionFixDTO struct {
	ASIN       string `json:"asin"`
	Title      string `json:"title"`
	Author     string `json:"author"`
	UserBookID int64  `json:"userBookId"`
	// FromEditionID is the entry's edition before the move (omitted:
	// none); FromFormat is its format: "audiobook", "other" (print or
	// ebook), or "" when unknown.
	FromEditionID *int64 `json:"fromEditionId"`
	FromFormat    string `json:"fromFormat"`
	ToEditionID   int64  `json:"toEditionId"`
	// Created says the app added this very entry; false means it is the
	// user's own.
	Created bool   `json:"created"`
	Slug    string `json:"slug,omitempty"`
	Status  string `json:"status,omitempty"`
	Message string `json:"message,omitempty"`
	// MovedReads and PendingReads count, for a move under way or part
	// done, the reads moved so far and those still to move.
	MovedReads   int `json:"movedReads,omitempty"`
	PendingReads int `json:"pendingReads,omitempty"`
}

type editionFixPreview struct {
	Books []editionFixDTO `json:"books"`
	// OwnHidden counts books from the user's own entries left out because
	// the preview was asked for without them.
	OwnHidden int `json:"ownHidden"`
	// NoEdition lists books whose entry has no edition at all. They aren't
	// moved: Put back couldn't restore "no edition", since it hasn't been
	// confirmed that Hardcover lets an entry's edition be cleared.
	NoEdition []editionFixDTO `json:"noEdition"`
	// BatchLimit is the most books one confirm can move.
	BatchLimit int `json:"batchLimit"`
}

func formatOf(ub hardcover.UserBook) string {
	if ub.Audiobook {
		return state.FormatAudiobook
	}
	return state.FormatOther
}

// editionFixPreview finds the books whose Hardcover entry isn't on the
// audiobook edition linked to their ASIN. It reads the user's library from
// Hardcover once. An entry counts as the app's only when its id is one the
// app logged adding: a book the user deleted and added again by hand is
// theirs, and so is any entry the log doesn't name.
func (s *Server) editionFixPreview(ctx context.Context, includeOwn bool) (editionFixPreview, error) {
	cands, err := s.store.EditionFixCandidates()
	if err != nil {
		return editionFixPreview{}, err
	}
	out := editionFixPreview{Books: []editionFixDTO{}, NoEdition: []editionFixDTO{}, BatchLimit: maxEditionFixBatch}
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
		if c.NotWanted || c.FixStatus == state.FixQueued || c.FixStatus == state.FixRunning || c.FixStatus == state.FixPartial {
			continue
		}
		ub, ok := library[c.BookID]
		if !ok || (ub.EditionID != nil && *ub.EditionID == c.EditionID) {
			continue
		}
		created := slices.Contains(c.InsertedUserBookIDs, ub.ID)
		if !created && !includeOwn {
			out.OwnHidden++
			continue
		}
		dto := editionFixDTO{
			ASIN: c.ASIN, Title: c.Title, Author: c.Author, UserBookID: ub.ID,
			FromEditionID: ub.EditionID, FromFormat: formatOf(ub), ToEditionID: c.EditionID,
			Created: created, Slug: c.Slug,
		}
		if ub.EditionID == nil {
			dto.FromFormat = state.FormatUnknown
			out.NoEdition = append(out.NoEdition, dto)
			continue
		}
		out.Books = append(out.Books, dto)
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
	// IncludeOwn says the user ticked "include books that were on my
	// shelf before the app": without it, no entry of theirs is moved,
	// even one sent by mistake or that became theirs since the preview.
	IncludeOwn bool `json:"includeOwn"`
	Books      []struct {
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
// edition to the same one, on the same entry, with the same ownership the
// user chose, or it is skipped.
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
	if len(req.Books) > maxEditionFixBatch {
		writeError(w, http.StatusBadRequest, fmt.Errorf("choose at most %d books at a time", maxEditionFixBatch))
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
		if !ok || seen[b.ASIN] || c.UserBookID != b.UserBookID || c.ToEditionID != b.ToEditionID ||
			b.FromEditionID == nil || !sameEdition(c.FromEditionID, b.FromEditionID) || (!c.Created && !req.IncludeOwn) {
			out.Skipped++
			continue
		}
		seen[b.ASIN] = true
		fixes = append(fixes, state.EditionFix{
			ASIN: c.ASIN, Title: c.Title, Author: c.Author, UserBookID: c.UserBookID,
			FromEditionID: c.FromEditionID, FromFormat: c.FromFormat, ToEditionID: c.ToEditionID, Created: c.Created,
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
	Partial  int             `json:"partial"`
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
		dto := editionFixDTO{
			ASIN: f.ASIN, Title: f.Title, Author: f.Author, UserBookID: f.UserBookID,
			FromEditionID: f.FromEditionID, FromFormat: f.FromFormat, ToEditionID: f.ToEditionID, Created: f.Created,
			Status: f.Status, Message: f.Message,
		}
		if f.Phase == state.PhaseMoving && f.Status != state.FixRestored {
			dto.MovedReads = len(f.MovedReadIDs)
			for _, id := range f.PlanReadIDs {
				if !slices.Contains(f.MovedReadIDs, id) {
					dto.PendingReads++
				}
			}
			if f.Status == state.FixDone {
				dto.PendingReads = 0 // reads the user moved elsewhere meanwhile
			}
		}
		out.Items = append(out.Items, dto)
		switch f.Status {
		case state.FixQueued:
			out.Queued++
		case state.FixRunning:
			out.Running++
		case state.FixDone:
			out.Done++
		case state.FixPartial:
			out.Partial++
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

// handleRetryEditionFix queues a part-done move again. It picks up from
// what Hardcover shows: reads already moved aren't moved again, and reads
// the user has put on another edition since stay there.
func (s *Server) handleRetryEditionFix(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err)
		return
	}
	ok, err := s.store.RetryEditionFix(r.PathValue("asin"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if !ok {
		writeError(w, http.StatusConflict, errors.New("this book's move isn't waiting for a retry"))
		return
	}
	s.wakeImportQueue()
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
// was one. It reports none when the move had to wait for the local
// database, so the worker pauses rather than spinning on a database that
// keeps failing.
func (s *Server) runNextEditionFix(ctx context.Context) bool {
	f, err := s.store.NextEditionFix()
	if err != nil {
		slog.Error("read edition fixes", "error", err)
		return false
	}
	if f == nil {
		return false
	}
	asin := f.ASIN
	var out fixOutcome
	err = s.exclusive(ctx, func() error {
		// While this waited for a sync, Remove or Forget may have dropped
		// the fix: read it again under the lock.
		cur, err := s.store.EditionFixFor(asin)
		if err != nil {
			out = waitForDB(err)
			return nil
		}
		if cur == nil || cur.Status != state.FixRunning {
			out = fixOutcome{gone: true}
			return nil
		}
		release, busy := s.claimBook(asin, "edition")
		if busy != "" {
			out = s.stopped(*cur, "Left alone while the book was being changed: try again")
			return nil
		}
		defer release()
		out = s.moveEdition(hardcover.WithBackground(ctx), *cur)
		return nil
	})
	if err != nil {
		if ctx.Err() != nil {
			return true // shutting down: the fix stays running and is requeued at start
		}
		if cur, rerr := s.store.EditionFixFor(asin); rerr != nil {
			out = waitForDB(rerr)
		} else if cur == nil {
			out = fixOutcome{gone: true}
		} else {
			out = s.stopped(*cur, err.Error())
		}
	}
	switch {
	case out.gone:
	case out.retryLater:
		slog.Warn("edition fix waits for the database", "asin", asin, "error", out.message)
		saveQueue(asin, "requeue edition fix", func() error { return s.store.RequeueEditionFix(asin, out.message) })
		return false
	default:
		saveQueue(asin, "record edition fix", func() error { return s.store.FinishEditionFix(asin, out.status, out.message, out.moved) })
		if out.status == state.FixFailed || out.status == state.FixPartial {
			slog.Warn("edition fix didn't finish", "asin", asin, "status", out.status, "reason", out.message)
		}
	}
	return true
}

// fixOutcome is how one run of a move ended.
type fixOutcome struct {
	status, message string
	moved           []int64
	// retryLater puts the fix back in the queue: the local database
	// failed before anything changed, or before a change was recorded.
	retryLater bool
	// gone means the fix was dropped meanwhile: nothing to record.
	gone bool
}

func waitForDB(err error) fixOutcome {
	return fixOutcome{retryLater: true, message: fmt.Sprintf("Waiting to try again: couldn't read or save this book's details here (%v)", err)}
}

// stopped ends a run that couldn't go on. A fix that hadn't written
// anything failed; one that may have needs attention, keeping what it
// moved so it can be retried or put back.
func (s *Server) stopped(f state.EditionFix, message string) fixOutcome {
	if f.Phase == state.PhaseNone {
		return fixOutcome{status: state.FixFailed, message: message}
	}
	return fixOutcome{status: state.FixPartial, message: message, moved: f.MovedReadIDs}
}

// moveEdition moves one entry, and the reads that were on its old
// edition, to the audiobook edition. It is safe to run again on a fix
// that stopped part way: before its first write it saves the reads it
// will move and marks the fix as moving, and a moving fix is reconciled
// with what Hardcover shows rather than trusted from the entry's edition
// alone. A fix that hasn't started never claims a change it didn't make:
// an entry already on the audiobook edition is left alone, with nothing to
// put back.
func (s *Server) moveEdition(ctx context.Context, f state.EditionFix) fixOutcome {
	rb, err := s.store.ReviewBook(f.ASIN)
	if err != nil {
		return waitForDB(err)
	}
	started := f.Phase == state.PhaseMoving
	if rb != nil && rb.Decision == state.DecisionNotWanted {
		if !started {
			return fixOutcome{status: state.FixSkipped, message: "Left alone: the book is marked Not wanted"}
		}
		return s.stopped(f, "Stopped part way: the book is now marked Not wanted. Put back undoes what moved.")
	}
	if !started {
		// The target must still be the audiobook edition linked to the
		// Audible copy that the user saw.
		rec, err := s.store.Edition(f.ASIN)
		if err != nil {
			return waitForDB(err)
		}
		if rec == nil || !rec.Audiobook || !rec.ASINLinked || rec.EditionID == nil || *rec.EditionID != f.ToEditionID {
			return fixOutcome{status: state.FixSkipped, message: "Left alone: its linked audiobook edition changed since you looked"}
		}
		if f.FromEditionID == nil {
			return fixOutcome{status: state.FixSkipped, message: "Left alone: it had no edition, so it couldn't be put back"}
		}
	}
	fx, err := s.fixer()
	if err != nil {
		return s.stopped(f, err.Error())
	}
	ed, reads, found, err := fx.EntryEditions(ctx, f.UserBookID)
	switch {
	case err != nil:
		return s.stopped(f, fmt.Sprintf("Couldn't read the book from Hardcover: %v", err))
	case !found && !started:
		return fixOutcome{status: state.FixSkipped, message: "Left alone: the book isn't on your Hardcover shelf any more"}
	case !found:
		return fixOutcome{status: state.FixSkipped, message: "The book left your Hardcover shelf part way through, so there's nothing more to move", moved: f.MovedReadIDs}
	}
	if !started {
		switch {
		case ed != nil && *ed == f.ToEditionID:
			return fixOutcome{status: state.FixSkipped, message: "Left alone: it was already on the audiobook edition, so there's nothing to put back"}
		case !sameEdition(ed, f.FromEditionID):
			return fixOutcome{status: state.FixSkipped, message: "Left alone: its edition changed on Hardcover since you looked"}
		}
		var plan []int64
		for _, r := range reads {
			if r.EditionID != nil && *r.EditionID == *f.FromEditionID {
				plan = append(plan, r.ID) // a read the user put on another edition stays there
			}
		}
		if err := s.store.StartEditionFixMove(f.ASIN, plan); err != nil {
			return waitForDB(err)
		}
		f.Phase, f.PlanReadIDs, f.MovedReadIDs = state.PhaseMoving, plan, nil
	}

	// The entry: move it if it is still on the old edition.
	switch {
	case ed != nil && *ed == f.ToEditionID:
		// Moved by an earlier run of this fix.
	case sameEdition(ed, f.FromEditionID) && len(f.MovedReadIDs) > 0:
		// Reads only move once the entry has, so the entry was moved and
		// then put back on its old edition, by the user: leave it there.
		return s.stopped(f, "Its edition was changed back on Hardcover after the move began, so it was left there. Put back returns the reads that moved.")
	case sameEdition(ed, f.FromEditionID):
		if err := fx.SetEntryEdition(ctx, f.UserBookID, f.ToEditionID); err != nil {
			// An error doesn't prove the write didn't land: look again.
			ed2, reads2, found2, err2 := fx.EntryEditions(ctx, f.UserBookID)
			switch {
			case err2 == nil && found2 && ed2 != nil && *ed2 == f.ToEditionID:
				reads = reads2
			case err2 == nil && found2 && sameEdition(ed2, f.FromEditionID) && len(f.MovedReadIDs) == 0:
				// Nothing changed: the fix can start over cleanly.
				if rerr := s.store.ResetEditionFixMove(f.ASIN); rerr != nil {
					return s.stopped(f, fmt.Sprintf("Hardcover didn't change the edition: %v", err))
				}
				return fixOutcome{status: state.FixFailed, message: fmt.Sprintf("Hardcover didn't change the edition: %v", err)}
			default:
				return s.stopped(f, fmt.Sprintf("Hardcover may not have changed the edition (%v). Retry checks again.", err))
			}
		}
	default:
		if len(f.MovedReadIDs) == 0 {
			return fixOutcome{status: state.FixSkipped, message: "Left alone: its edition changed on Hardcover while it was moving"}
		}
		return s.stopped(f, "Its edition changed on Hardcover part way through. Put back returns the reads that moved.")
	}

	// The reads: a planned read on the audiobook edition has moved; one on
	// the old edition still has to; one elsewhere, or gone, the user moved
	// or deleted, and stays as it is.
	moved := slices.Clone(f.MovedReadIDs)
	var pending []int64
	for _, r := range reads {
		if !slices.Contains(f.PlanReadIDs, r.ID) || r.EditionID == nil {
			continue
		}
		switch {
		case *r.EditionID == f.ToEditionID:
			if !slices.Contains(moved, r.ID) {
				moved = append(moved, r.ID)
			}
		case *r.EditionID == *f.FromEditionID:
			pending = append(pending, r.ID)
		}
	}
	// Log the move before anything else, so Put back and Remove can undo
	// it whatever happens next.
	if err := s.logEditionFix(f, moved); err != nil {
		return waitForDB(err)
	}
	for i, id := range pending {
		if err := fx.SetReadEdition(ctx, id, f.ToEditionID); err != nil {
			left := len(pending) - i
			return fixOutcome{status: state.FixPartial, moved: moved, message: fmt.Sprintf(
				"Moved to the audiobook edition, but %d of its %d reads still need moving (%v)", left, len(moved)+left, err)}
		}
		moved = append(moved, id)
		if err := s.store.SaveEditionFixProgress(f.ASIN, moved); err != nil {
			return waitForDB(err)
		}
		if err := s.logEditionFix(f, moved); err != nil {
			return waitForDB(err)
		}
	}
	return fixOutcome{status: state.FixDone, message: "Moved to the audiobook edition", moved: moved}
}

// logEditionFix records a move so Put back, and Remove, can undo it. It
// replaces the book's earlier record in one transaction, so a failure
// can't leave it with none.
func (s *Server) logEditionFix(f state.EditionFix, moved []int64) error {
	act := state.SyncAction{
		ASIN: f.ASIN, Kind: state.ActionEditionFixed, UserBookID: f.UserBookID,
		SetEditionID: f.ToEditionID, MovedReadIDs: slices.Clone(moved),
	}
	if act.MovedReadIDs == nil {
		act.MovedReadIDs = []int64{}
	}
	if f.FromEditionID != nil {
		act.PrevEditionID = *f.FromEditionID
	}
	return s.store.ReplaceActionKind(act)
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
	if f == nil || (f.Status != state.FixDone && f.Status != state.FixPartial) {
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
		// Read the fix again under the lock: a retry may have started.
		f, err := s.store.EditionFixFor(asin)
		if err != nil {
			outcome = fail(http.StatusInternalServerError, "%v", err)
			return nil
		}
		if f == nil || (f.Status != state.FixDone && f.Status != state.FixPartial) {
			outcome = fail(http.StatusConflict, "this book's move is under way: try again when it finishes")
			return nil
		}
		act := state.SyncAction{ASIN: asin, Kind: state.ActionEditionFixed, UserBookID: f.UserBookID,
			PrevEditionID: *f.FromEditionID, SetEditionID: f.ToEditionID, MovedReadIDs: f.MovedReadIDs}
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
