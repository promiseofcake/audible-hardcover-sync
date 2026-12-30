package webui

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/kbuechl/audible-hardcover-sync/internal/app"
	"github.com/kbuechl/audible-hardcover-sync/internal/state"
)

// The import queue. Every Add from Audible, one book or "Add all missing",
// goes into a queue saved in the database, and one worker runs the imports
// in order, so they never compete with each other, a busy sync only delays
// them, and a restart picks up where the queue stopped. The sync never
// queues anything: only the user's own press of an Add button does.

var (
	// importAttemptLimit bounds one try at an import.
	importAttemptLimit = 5 * time.Minute
	// importPendingRecheck is how soon an import Hardcover is still
	// fetching is looked at again.
	importPendingRecheck = 30 * time.Second
	// importRetryAfter is how soon an import is tried again after
	// Hardcover couldn't be reached.
	importRetryAfter = time.Minute
	// importBusyRetry is how soon an import is tried again when its book
	// is being changed.
	importBusyRetry = 10 * time.Second
	// importIdleWait is how long the worker sleeps with nothing due.
	importIdleWait = time.Minute
)

// maxImportAttempts is how many times an import that couldn't reach
// Hardcover is tried before the queue gives up on it.
const maxImportAttempts = 5

// StartImportQueue starts the worker that runs queued imports, putting back
// in the queue any that were running when the app stopped. It stops when
// ctx ends.
func (s *Server) StartImportQueue(ctx context.Context) {
	if n, err := s.store.RequeueRunningImports(); err != nil {
		slog.Error("requeue running imports", "error", err)
	} else if n > 0 {
		slog.Info("resuming imports from before the restart", "count", n)
	}
	go s.runImportQueue(ctx)
}

func (s *Server) wakeImportQueue() {
	select {
	case s.queueWake <- struct{}{}:
	default:
	}
}

func (s *Server) runImportQueue(ctx context.Context) {
	for {
		for ctx.Err() == nil && s.runNextImport(ctx) {
		}
		wait := importIdleWait
		if at, ok, err := s.store.NextImportDue(); err == nil && ok {
			wait = max(time.Until(at), 0)
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-s.queueWake:
		case <-timer.C:
		}
		timer.Stop()
	}
}

// runNextImport runs the next due import and reports whether there was one.
func (s *Server) runNextImport(ctx context.Context) bool {
	it, err := s.store.NextImport(time.Now())
	if err != nil {
		slog.Error("read import queue", "error", err)
		return false
	}
	if it == nil {
		return false
	}
	s.runQueuedImport(ctx, *it)
	return true
}

func (s *Server) runQueuedImport(ctx context.Context, it state.ImportItem) {
	retry := func(after time.Duration, message string) {
		if err := s.store.RetryImport(it.ASIN, time.Now().Add(after), message); err != nil {
			slog.Error("requeue import", "asin", it.ASIN, "error", err)
		}
	}
	finish := func(out state.ImportItem) {
		out.ASIN, out.Attempts = it.ASIN, it.Attempts
		if err := s.store.FinishImport(out); err != nil {
			slog.Error("record import outcome", "asin", it.ASIN, "error", err)
		}
		logImportOutcome(out)
	}

	release, busy := s.claimBook(it.ASIN, "import")
	if busy != "" {
		retry(importBusyRetry, "Waiting while this book is being changed")
		return
	}
	defer release()

	if rb, err := s.store.ReviewBook(it.ASIN); err == nil && rb != nil && rb.Decision == state.DecisionNotWanted {
		finish(state.ImportItem{Status: state.ImportFailed, Message: "Skipped: this book is marked Not wanted"})
		return
	}

	var body any
	run := func() error {
		now, err := s.currentMatch(it.ASIN)
		switch {
		case err != nil:
			body = fail(http.StatusInternalServerError, "%v", err)
		case now != (matchState{matched: it.Matched, bookID: it.MatchBookID}):
			body = fail(http.StatusConflict, "this book's match changed after it was queued, so nothing was imported: press Add again")
		default:
			actx, cancel := context.WithTimeout(ctx, importAttemptLimit)
			defer cancel()
			_, body = s.importAudible(actx, audibleImportRequest{ASIN: it.ASIN, HardcoverBookID: it.BookID})
		}
		return nil
	}
	if s.svc == nil {
		run()
	} else {
		// One worker means imports never wait on each other; a sync only
		// delays them. Wait it out however long it runs.
		for {
			err := s.svc.Exclusive(ctx, run)
			if errors.Is(err, app.ErrSyncRunning) && ctx.Err() == nil {
				_ = s.store.SetImportMessage(it.ASIN, "Waiting for the sync to finish")
				continue
			}
			if ctx.Err() != nil {
				// Shutting down: the item stays running, and is queued
				// again when the app starts.
				return
			}
			if err != nil {
				body = fail(http.StatusInternalServerError, "%v", err)
			}
			break
		}
	}

	switch b := body.(type) {
	case audibleImportResponse:
		switch b.Status {
		case "added":
			msg := "Added to Hardcover"
			if !b.Linked {
				msg = "Added to Hardcover, but Hardcover didn't link the Audible ASIN to the edition"
			}
			finish(state.ImportItem{Status: state.ImportDone, Message: msg, ResultBookID: b.HardcoverBookID,
				EditionID: b.EditionID, Slug: b.Slug, Linked: b.Linked})
		case "elsewhere":
			finish(state.ImportItem{Status: state.ImportElsewhere, Message: b.Message, ResultBookID: b.HardcoverBookID, Slug: b.Slug})
		case "pending":
			// Hardcover is still fetching it: check again soon. The pending
			// record means a check never imports twice, and gives up after
			// a while (pendingReconcileAge).
			retry(importPendingRecheck, "Hardcover is still fetching it from Audible")
		default:
			finish(state.ImportItem{Status: state.ImportFailed, Message: "unexpected import outcome " + b.Status})
		}
	case *apiError:
		if b.retry && it.Attempts < maxImportAttempts {
			retry(importRetryAfter, "Couldn't reach Hardcover; trying again shortly")
			return
		}
		finish(state.ImportItem{Status: state.ImportFailed, Message: b.err.Error()})
	default:
		finish(state.ImportItem{Status: state.ImportFailed, Message: "the import didn't report an outcome"})
	}
}

// importItemDTO is one queued import as the browser sees it.
type importItemDTO struct {
	ASIN   string `json:"asin"`
	Title  string `json:"title"`
	Author string `json:"author"`
	// Status is queued, running, done, elsewhere or failed.
	Status          string `json:"status"`
	Message         string `json:"message,omitempty"`
	HardcoverBookID int64  `json:"hardcoverBookId,omitempty"`
	EditionID       int64  `json:"editionId,omitempty"`
	Slug            string `json:"slug,omitempty"`
	Linked          bool   `json:"linked"`
	// Position is the item's place among those waiting, from 1; 0 when it
	// isn't waiting.
	Position int `json:"position,omitempty"`
}

type importQueueDTO struct {
	Items     []importItemDTO `json:"items"`
	Queued    int             `json:"queued"`
	Running   int             `json:"running"`
	Done      int             `json:"done"`
	Elsewhere int             `json:"elsewhere"`
	Failed    int             `json:"failed"`
}

func (s *Server) importQueueDTO() (importQueueDTO, error) {
	items, err := s.store.ImportQueue()
	if err != nil {
		return importQueueDTO{}, err
	}
	out := importQueueDTO{Items: make([]importItemDTO, 0, len(items))}
	for _, it := range items {
		d := importItemDTO{
			ASIN: it.ASIN, Title: it.Title, Author: it.Author, Status: it.Status, Message: it.Message,
			HardcoverBookID: it.ResultBookID, EditionID: it.EditionID, Slug: it.Slug, Linked: it.Linked,
		}
		switch it.Status {
		case state.ImportQueued:
			out.Queued++
			d.Position = out.Queued + out.Running
		case state.ImportRunning:
			out.Running++
			d.Position = out.Queued + out.Running
		case state.ImportDone:
			out.Done++
		case state.ImportElsewhere:
			out.Elsewhere++
		case state.ImportFailed:
			out.Failed++
		}
		out.Items = append(out.Items, d)
	}
	return out, nil
}

func (s *Server) handleImportQueue(w http.ResponseWriter, r *http.Request) {
	q, err := s.importQueueDTO()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, q)
}

func (s *Server) handleQueuedImport(w http.ResponseWriter, r *http.Request) {
	s.writeQueuedImport(w, r.PathValue("asin"))
}

func (s *Server) writeQueuedImport(w http.ResponseWriter, asin string) {
	q, err := s.importQueueDTO()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	for _, it := range q.Items {
		if it.ASIN == asin {
			writeJSON(w, http.StatusOK, it)
			return
		}
	}
	writeError(w, http.StatusNotFound, errors.New("this book isn't in the import queue"))
}

// enqueue adds one book to the queue. The Hardcover book the import adds
// the edition to always comes from the server when the import runs: the
// book's match then, which must be the one it had when queued.
func (s *Server) enqueue(asin string, bookID *int64) (added bool, err *apiError) {
	bs, gerr := s.store.Get(asin)
	if gerr != nil {
		return false, fail(http.StatusInternalServerError, "%v", gerr)
	}
	if bs == nil {
		return false, fail(http.StatusNotFound, "%s isn't in your synced Audible library", asin)
	}
	expect, merr := s.currentMatch(asin)
	if merr != nil {
		return false, fail(http.StatusInternalServerError, "%v", merr)
	}
	if bookID != nil && (!expect.matched || expect.bookID != *bookID) {
		return false, fail(http.StatusConflict, "this book is matched to another Hardcover book now: reload the page")
	}
	added, qerr := s.store.EnqueueImport(state.ImportItem{
		ASIN: asin, Title: bs.Title, Author: bs.Author, BookID: bookID,
		Matched: expect.matched, MatchBookID: expect.bookID,
	})
	if qerr != nil {
		return false, fail(http.StatusInternalServerError, "%v", qerr)
	}
	return added, nil
}

// handleAudibleImport queues one book's import from Audible and answers
// with its place in the queue.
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
	if _, e := s.enqueue(req.ASIN, req.HardcoverBookID); e != nil {
		writeError(w, e.status, e.err)
		return
	}
	s.wakeImportQueue()
	s.writeQueuedImport(w, req.ASIN)
}

type addMissingResponse struct {
	// Added is how many books were queued; AlreadyQueued were waiting or
	// running already.
	Added         int `json:"added"`
	AlreadyQueued int `json:"alreadyQueued"`
}

// handleAddAllMissing queues an import for every book whose audiobook
// edition is missing from Hardcover: matched books not marked Not wanted,
// without an import that is pending or landed elsewhere.
func (s *Server) handleAddAllMissing(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err)
		return
	}
	recs, err := s.missingAudiobooks()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	var out addMissingResponse
	for _, rec := range recs {
		bookID := rec.BookID
		added, e := s.enqueue(rec.ASIN, &bookID)
		if e != nil {
			writeError(w, e.status, e.err)
			return
		}
		if added {
			out.Added++
		} else {
			out.AlreadyQueued++
		}
	}
	if out.Added > 0 {
		s.wakeImportQueue()
	}
	writeJSON(w, http.StatusOK, out)
}

// missingAudiobooks lists the books "Add all missing" queues.
func (s *Server) missingAudiobooks() ([]state.EditionRecord, error) {
	recs, err := s.store.ListMissingAudio()
	if err != nil {
		return nil, err
	}
	pending, err := s.store.PendingImportASINs()
	if err != nil {
		return nil, err
	}
	var out []state.EditionRecord
	for _, rec := range recs {
		if pending[rec.ASIN] {
			continue
		}
		if c, err := s.store.ImportConflictFor(rec.ASIN); err != nil {
			return nil, err
		} else if c != nil {
			continue // landed elsewhere before: the user looks at it first
		}
		if rb, err := s.store.ReviewBook(rec.ASIN); err != nil {
			return nil, err
		} else if rb != nil && rb.Decision == state.DecisionNotWanted {
			continue
		}
		out = append(out, rec)
	}
	return out, nil
}

// handleCancelImports removes every import still waiting its turn; the one
// running finishes.
func (s *Server) handleCancelImports(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err)
		return
	}
	n, err := s.store.CancelQueuedImports()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"cancelled": n})
}

// handleCancelImport removes one book's import if it is still waiting.
func (s *Server) handleCancelImport(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err)
		return
	}
	ok, err := s.store.CancelQueuedImport(r.PathValue("asin"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if !ok {
		writeError(w, http.StatusConflict, errors.New("this import isn't waiting any more: it is running or finished"))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleClearImports removes finished imports from the list.
func (s *Server) handleClearImports(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err)
		return
	}
	if err := s.store.ClearFinishedImports(); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
