package webui

import (
	"context"
	"errors"
	"fmt"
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
	if n, err := s.store.QueueUnfollowedPendingImports(); err != nil {
		slog.Error("queue pending imports", "error", err)
	} else if n > 0 {
		slog.Info("checking imports sent earlier", "count", n)
	}
	if n, err := s.store.RequeueRunningReadDateFixes(); err != nil {
		slog.Error("requeue running read date fixes", "error", err)
	} else if n > 0 {
		slog.Info("resuming read date fixes from before the restart", "count", n)
	}
	if n, err := s.store.RequeueRunningEditionFixes(); err != nil {
		slog.Error("requeue running edition fixes", "error", err)
	} else if n > 0 {
		slog.Info("resuming edition fixes from before the restart", "count", n)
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
		// Imports first; edition fixes run when no import is due.
		for ctx.Err() == nil && (s.runNextImport(ctx) || s.runNextEditionFix(ctx) || s.runNextReadDateFix(ctx)) {
		}
		// This is the only worker, and it is between imports: an item
		// still marked running had its outcome lost (the database refused
		// the write). Put it back, as a check if it was sent.
		if n, err := s.store.RequeueRunningImports(); err != nil {
			slog.Error("requeue running imports", "error", err)
		} else if n > 0 {
			slog.Warn("requeued imports whose outcome wasn't saved", "count", n)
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
	retry := func(after time.Duration, message string, failed bool) {
		saveQueue(it.ASIN, "requeue import", func() error {
			return s.store.RetryImport(it.ASIN, time.Now().Add(after), message, failed)
		})
	}
	finish := func(out state.ImportItem) {
		out.ASIN, out.Attempts = it.ASIN, it.Attempts
		saveQueue(it.ASIN, "record import outcome", func() error { return s.store.FinishImport(out) })
		logImportOutcome(out)
	}

	if !s.importStillWanted(it, retry, finish) {
		return
	}

	var body any
	// handled means run already put the item back or finished it.
	handled := false
	run := func() error {
		// The book is claimed only once the sync lock is held, so while
		// the import waits for a sync the user can still change the book.
		release, busy := s.claimBook(it.ASIN, "import")
		if busy != "" {
			retry(importBusyRetry, "Waiting while this book is being changed", false)
			handled = true
			return nil
		}
		defer release()
		// Look again: the book may have changed while the import waited.
		if !s.importStillWanted(it, retry, finish) {
			handled = true
			return nil
		}
		now, err := s.currentMatch(it.ASIN)
		switch {
		case err != nil:
			body = fail(http.StatusInternalServerError, "%v", err)
		case now != (matchState{matched: it.Matched, bookID: it.MatchBookID}):
			// The match may have changed because this very import
			// finished and the app stopped before the queue heard: then
			// the audiobook is already there, on the book it's matched to.
			if rec, err := s.store.Edition(it.ASIN); err == nil && rec != nil && rec.Imported && now.matched && rec.BookID == now.bookID {
				res := audibleImportResponse{Status: "added", HardcoverBookID: rec.BookID, Slug: rec.Slug, Linked: rec.ASINLinked}
				if rec.EditionID != nil {
					res.EditionID = *rec.EditionID
				}
				body = res
				return nil
			}
			if p, err := s.store.PendingImport(it.ASIN); err == nil && p != nil {
				body = fail(http.StatusConflict, "this book's match changed after its import was sent to Hardcover, so the queue stopped following it. It may still finish on Hardcover: check the book on hardcover.app")
			} else {
				body = fail(http.StatusConflict, "this book's match changed after it was queued, so nothing was imported: press Add again")
			}
		default:
			// Say what is happening now, in place of any earlier wait.
			msg := "Sending it to Hardcover"
			if p, err := s.store.PendingImport(it.ASIN); err == nil && p != nil {
				msg = "Checking with Hardcover"
			}
			_ = s.store.SetImportMessage(it.ASIN, msg)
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
		if s.svc.Syncing() {
			_ = s.store.SetImportMessage(it.ASIN, "Waiting for the sync to finish")
		}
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
	if handled {
		return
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
			retry(importPendingRecheck, "Hardcover is still fetching it from Audible", false)
		default:
			finish(state.ImportItem{Status: state.ImportFailed, Message: "unexpected import outcome " + b.Status})
		}
	case *apiError:
		if b.retry && it.Failures+1 < maxImportAttempts {
			retry(importRetryAfter, "Couldn't reach Hardcover; trying again shortly", true)
			return
		}
		finish(state.ImportItem{Status: state.ImportFailed, Message: b.err.Error()})
	default:
		finish(state.ImportItem{Status: state.ImportFailed, Message: "the import didn't report an outcome"})
	}
}

// importStillWanted checks, before an import is sent, that the book isn't
// Not wanted. An import already sent is always followed to its end. A decision that can't be read puts the import back to try
// later rather than sending it. ok is false when the item was handled.
func (s *Server) importStillWanted(it state.ImportItem, retry func(time.Duration, string, bool), finish func(state.ImportItem)) bool {
	if p, err := s.store.PendingImport(it.ASIN); err == nil && p != nil {
		// Already sent: keep checking it to the end, whatever the book's
		// choice now. A check only reads Hardcover.
		return true
	}
	rb, err := s.store.ReviewBook(it.ASIN)
	if err != nil {
		slog.Error("read review book for import", "asin", it.ASIN, "error", err)
		retry(importBusyRetry, "Couldn't read this book's Sync or Not wanted choice; trying again shortly", false)
		return false
	}
	if rb != nil && rb.Decision == state.DecisionNotWanted {
		finish(state.ImportItem{Status: state.ImportFailed, Message: "Skipped: this book is marked Not wanted"})
		return false
	}
	return true
}

// saveQueue writes a queue change, trying a few times: a lost write would
// leave the item running until the worker next finds it idle.
func saveQueue(asin, what string, write func() error) {
	var err error
	for i := 0; i < 3; i++ {
		if err = write(); err == nil {
			return
		}
		time.Sleep(time.Duration(i+1) * 200 * time.Millisecond)
	}
	slog.Error(what, "asin", asin, "error", err)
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
	Items []importItemDTO `json:"items"`
	// Queued haven't been sent to Hardcover; Checking were sent and wait
	// to be checked again.
	Queued    int `json:"queued"`
	Checking  int `json:"checking"`
	Running   int `json:"running"`
	Done      int `json:"done"`
	Elsewhere int `json:"elsewhere"`
	Failed    int `json:"failed"`
}

func toImportDTO(it state.ImportItem) importItemDTO {
	return importItemDTO{
		ASIN: it.ASIN, Title: it.Title, Author: it.Author, Status: it.Status, Message: it.Message,
		HardcoverBookID: it.ResultBookID, EditionID: it.EditionID, Slug: it.Slug, Linked: it.Linked,
	}
}

func (s *Server) importQueueDTO() (importQueueDTO, error) {
	items, err := s.store.ImportQueue()
	if err != nil {
		return importQueueDTO{}, err
	}
	now := time.Now()
	out := importQueueDTO{Items: make([]importItemDTO, 0, len(items))}
	line := 0
	for _, it := range items {
		d := toImportDTO(it)
		switch it.Status {
		case state.ImportQueued:
			out.Queued++
			// Only an item that is due has a place in line; one waiting
			// to try again says so in its message.
			if !it.NextTryAt.After(now) {
				line++
				d.Position = line
			}
		case state.ImportChecking:
			out.Checking++
			// It runs in queue order with the others, without a place of
			// its own to show.
			if !it.NextTryAt.After(now) {
				line++
			}
		case state.ImportRunning:
			out.Running++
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
	it, err := s.store.QueuedImport(r.PathValue("asin"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if it == nil {
		writeError(w, http.StatusNotFound, errors.New("this book isn't in the import queue"))
		return
	}
	writeJSON(w, http.StatusOK, toImportDTO(*it))
}

// writeQueuedImport answers with the book's item and its place in line.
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

// missingBookDTO is one book "Add all missing" would queue.
type missingBookDTO struct {
	ASIN            string `json:"asin"`
	Title           string `json:"title"`
	Author          string `json:"author"`
	HardcoverBookID int64  `json:"hardcoverBookId"`
	HasAudiobook    bool   `json:"hasAudiobook"`
}

// addMissingPreview is what "Add all missing" would do, for the user to
// confirm: the books it queues and how many it leaves out, and why.
type addMissingPreview struct {
	Books         []missingBookDTO `json:"books"`
	AlreadyQueued int              `json:"alreadyQueued"`
	Pending       int              `json:"pending"`
	Elsewhere     int              `json:"elsewhere"`
	NotWanted     int              `json:"notWanted"`
}

func (s *Server) addMissingPreview() (addMissingPreview, map[string]state.MissingAudioCandidate, error) {
	cands, err := s.store.MissingAudioCandidates()
	if err != nil {
		return addMissingPreview{}, nil, err
	}
	out := addMissingPreview{Books: []missingBookDTO{}}
	eligible := map[string]state.MissingAudioCandidate{}
	for _, c := range cands {
		switch {
		case c.Eligible():
			eligible[c.ASIN] = c
			out.Books = append(out.Books, missingBookDTO{ASIN: c.ASIN, Title: c.Title, Author: c.Author, HardcoverBookID: c.BookID, HasAudiobook: c.HasAudiobook})
		case c.NotWanted:
			out.NotWanted++
		case c.Elsewhere:
			out.Elsewhere++
		case c.Pending:
			out.Pending++
		default:
			out.AlreadyQueued++
		}
	}
	return out, eligible, nil
}

// handleAddMissingPreview shows what "Add all missing" would queue.
func (s *Server) handleAddMissingPreview(w http.ResponseWriter, r *http.Request) {
	p, _, err := s.addMissingPreview()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// maxAddMissing bounds one "Add all missing".
const maxAddMissing = 2000

type addMissingRequest struct {
	// Books are the ones the user confirmed, from the preview.
	Books []struct {
		ASIN            string `json:"asin"`
		HardcoverBookID int64  `json:"hardcoverBookId"`
	} `json:"books"`
}

type addMissingResponse struct {
	// Added is how many books were queued. Skipped were in the confirmed
	// list but no longer fit (queued meanwhile, matched to another book,
	// Not wanted, …), and weren't queued.
	Added   int `json:"added"`
	Skipped int `json:"skipped"`
}

// handleAddAllMissing queues the books the user confirmed from the preview,
// and only those: each must still be on the list, unchanged, or it is
// skipped. All of them are queued in one transaction.
func (s *Server) handleAddAllMissing(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err)
		return
	}
	var req addMissingRequest
	if e := decodeJSONBodyUpTo(w, r, &req, 128<<10); e != nil {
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
	_, eligible, err := s.addMissingPreview()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	var items []state.ImportItem
	seen := map[string]bool{}
	var out addMissingResponse
	for _, b := range req.Books {
		c, ok := eligible[b.ASIN]
		if !ok || seen[b.ASIN] || c.BookID != b.HardcoverBookID {
			out.Skipped++
			continue
		}
		seen[b.ASIN] = true
		bookID := c.BookID
		items = append(items, state.ImportItem{
			ASIN: c.ASIN, Title: c.Title, Author: c.Author, BookID: &bookID,
			Matched: true, MatchBookID: c.BookID,
		})
	}
	added, err := s.store.EnqueueImports(items)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	out.Added = added
	out.Skipped += len(items) - added
	if added > 0 {
		s.wakeImportQueue()
	}
	writeJSON(w, http.StatusOK, out)
}

// handleCancelImports removes every import still waiting its turn; the one
// running finishes.
func (s *Server) handleCancelImports(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err)
		return
	}
	n, carryOn, err := s.store.CancelQueuedImports()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	// carryOn imports were already sent, or are running: they finish.
	writeJSON(w, http.StatusOK, map[string]int{"cancelled": n, "carryOn": carryOn})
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
		writeError(w, http.StatusConflict, errors.New("this import can't be stopped: it was already sent to Hardcover, or it has finished"))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleRemoveImport removes one finished import from the list.
func (s *Server) handleRemoveImport(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err)
		return
	}
	ok, err := s.store.RemoveFinishedImport(r.PathValue("asin"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if !ok {
		writeError(w, http.StatusConflict, errors.New("this import hasn't finished"))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleClearImports removes the imports that were added from the list;
// failed ones stay until they are tried again or removed.
func (s *Server) handleClearImports(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err)
		return
	}
	if err := s.store.ClearAddedImports(); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
