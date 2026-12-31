package webui

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"

	"github.com/kbuechl/audible-hardcover-sync/internal/app"
	"github.com/kbuechl/audible-hardcover-sync/internal/audible"
	"github.com/kbuechl/audible-hardcover-sync/internal/hardcover"
	"github.com/kbuechl/audible-hardcover-sync/internal/state"
	"github.com/kbuechl/audible-hardcover-sync/internal/sync"
)

// Fix read dates. Hardcover dates a read it adds for a Read book with the
// day of the write, so books the sync marked Read show the sync day
// instead of when the user finished them. Fix read dates lists the reads
// the app created whose dates are the sync day, with Audible's finish
// date beside them, and sets the ones the user confirms: the finish date
// to Audible's (or none, when Audible has none) and a start date that is
// the sync day to none. It never changes a read the user added, or a date
// that isn't the sync day (the user may have set it). Each change is
// logged with the dates it replaced, so Put back can restore them.

// ReadDater is the part of the Hardcover client Fix read dates uses.
type ReadDater interface {
	ReadDatesFor(ctx context.Context, readIDs []int64) (map[int64]hardcover.ReadDates, error)
	SetReadDateStrings(ctx context.Context, readID int64, startedAt, finishedAt string) error
}

// maxReadDateBatch caps the reads one confirm can change.
const maxReadDateBatch = 1000

func (s *Server) dater() (ReadDater, error) {
	if s.testDater != nil {
		return s.testDater, nil
	}
	if s.svc != nil {
		if hc := s.svc.Hardcover(); hc != nil {
			return hc, nil
		}
		return nil, errors.New("Hardcover isn't connected: add your API token in Settings")
	}
	return nil, errors.New("Hardcover isn't connected")
}

func (s *Server) audibleLibrary(ctx context.Context) ([]audible.LibraryItem, error) {
	if s.testAudibleLibrary != nil {
		return s.testAudibleLibrary(ctx)
	}
	if s.svc == nil {
		return nil, errors.New("Audible isn't connected")
	}
	return s.svc.AudibleLibrary(ctx)
}

// readDateDTO is one read Fix read dates would change, or has changed.
// Dates are YYYY-MM-DD, "" for none.
type readDateDTO struct {
	ReadID      int64  `json:"readId"`
	ASIN        string `json:"asin"`
	Title       string `json:"title"`
	Author      string `json:"author"`
	Slug        string `json:"slug,omitempty"`
	UserBookID  int64  `json:"userBookId"`
	Started     string `json:"started"`
	Finished    string `json:"finished"`
	NewStarted  string `json:"newStarted"`
	NewFinished string `json:"newFinished"`
	// Changes names what the fix does: see the change constants.
	Changes []string `json:"changes,omitempty"`
	Status  string   `json:"status,omitempty"`
	Message string   `json:"message,omitempty"`
}

// The changes a fix can make to a read.
const (
	changeCorrectFinish = "correct_finish" // the sync day becomes Audible's date
	changeAddFinish     = "add_finish"     // no finish date gets Audible's
	changeRemoveStart   = "remove_start"   // a sync-day start goes
	changeRemoveFinish  = "remove_finish"  // a sync-day finish goes: Audible has none
)

// readDateReview is a read Fix read dates won't change on its own, with
// why: the user can fix it on Hardcover.
type readDateReview struct {
	ReadID          int64  `json:"readId"`
	ASIN            string `json:"asin"`
	Title           string `json:"title"`
	Author          string `json:"author"`
	Slug            string `json:"slug,omitempty"`
	Started         string `json:"started"`
	Finished        string `json:"finished"`
	AudibleFinished string `json:"audibleFinished"`
	Reason          string `json:"reason"`
}

type readDatePreview struct {
	Reads      []readDateDTO    `json:"reads"`
	Review     []readDateReview `json:"review"`
	BatchLimit int              `json:"batchLimit"`
}

// Why a read goes to review instead of being fixed.
const (
	reviewListening = "Audible shows you listening to it again, so its finish date may be from another listen."
	reviewRelisten  = "You started it again after it was added, so Audible's finish date may be from a later listen."
	reviewLater     = "Audible's finish date is after the day it was added, so it may be from a later listen."
	reviewConflict  = "Its start date would come after Audible's finish date."
)

// proposeDates works out a read's new dates: the finish date becomes
// Audible's when the read has none or has the sync day, and none when
// Audible has none and the read has the sync day; a start date that is
// the sync day always goes, since Audible never says when a listen
// started. Any other date is left, since the user may have set it.
// conflict reports a start that would still come after the finish (the
// user's start, against Audible's finish), which only the user can sort
// out.
func proposeDates(cur hardcover.ReadDates, days []string, audibleFinished string) (started, finished string, changes []string, conflict bool) {
	started, finished = cur.StartedAt, cur.FinishedAt
	onSyncDay := func(d string) bool { return d != "" && slices.Contains(days, d) }
	switch {
	case audibleFinished != "" && cur.FinishedAt == "":
		finished = audibleFinished
		changes = append(changes, changeAddFinish)
	case audibleFinished != "" && onSyncDay(cur.FinishedAt) && cur.FinishedAt != audibleFinished:
		finished = audibleFinished
		changes = append(changes, changeCorrectFinish)
	case audibleFinished == "" && onSyncDay(cur.FinishedAt):
		finished = ""
		changes = append(changes, changeRemoveFinish)
	}
	if onSyncDay(cur.StartedAt) {
		started = ""
		changes = append(changes, changeRemoveStart)
	}
	conflict = started != "" && finished != "" && started > finished
	return started, finished, changes, conflict
}

// readDatePreview lists the reads the app created on books Audible shows
// as listened to the end whose dates Fix read dates would change, and the
// ones it won't change on its own, with why. It reads Audible's library
// and the reads' dates on Hardcover once each.
func (s *Server) readDatePreview(ctx context.Context) (readDatePreview, error) {
	out := readDatePreview{Reads: []readDateDTO{}, Review: []readDateReview{}, BatchLimit: maxReadDateBatch}
	cands, err := s.store.ReadDateCandidates()
	if err != nil {
		return out, err
	}
	// A read with a fix waiting, running or made stays out: Put back
	// first to fix it again, so the earlier dates aren't lost.
	busy := map[int64]bool{}
	fixes, err := s.store.ReadDateFixes()
	if err != nil {
		return out, err
	}
	for _, f := range fixes {
		switch f.Status {
		case state.DatesQueued, state.DatesRunning, state.DatesDone, state.DatesUnverified:
			busy[f.ReadID] = true
		}
	}
	var ids []int64
	for _, c := range cands {
		if !c.NotWanted {
			ids = append(ids, c.ReadIDs...)
		}
	}
	if len(ids) == 0 {
		return out, nil
	}
	items, err := s.audibleLibrary(ctx)
	if err != nil {
		return out, fmt.Errorf("couldn't read your Audible library: %w", err)
	}
	lib := map[string]audible.LibraryItem{}
	for _, it := range items {
		lib[it.ASIN] = it
	}
	d, err := s.dater()
	if err != nil {
		return out, err
	}
	dates, err := d.ReadDatesFor(ctx, ids)
	if err != nil {
		return out, fmt.Errorf("couldn't read your reads from Hardcover: %w", err)
	}
	seen := map[int64]bool{}
	for _, c := range cands {
		it, ok := lib[c.ASIN]
		if c.NotWanted || !ok {
			continue
		}
		var reason string
		switch {
		case !sync.CompletedListen(it) && it.FinishedAt == nil:
			continue // not finished on Audible: nothing to go by
		case !sync.CompletedListen(it):
			reason = reviewListening
		case c.Relistened:
			reason = reviewRelisten
		case it.FinishedAt != nil && it.FinishedAt.After(c.At):
			reason = reviewLater
		}
		audibleFinished := ""
		if it.FinishedAt != nil {
			audibleFinished = hardcover.CalendarDate(*it.FinishedAt)
		}
		for _, id := range c.ReadIDs {
			cur, ok := dates[id]
			if !ok || seen[id] || busy[id] || (c.UserBookID != 0 && cur.UserBookID != c.UserBookID) {
				continue
			}
			seen[id] = true
			started, finished, changes, conflict := proposeDates(cur, hardcover.WriteDays(c.At), audibleFinished)
			if len(changes) == 0 && !conflict {
				continue
			}
			why := reason
			if why == "" && conflict {
				why = reviewConflict
			}
			if why != "" {
				out.Review = append(out.Review, readDateReview{
					ReadID: id, ASIN: c.ASIN, Title: c.Title, Author: c.Author, Slug: c.Slug,
					Started: cur.StartedAt, Finished: cur.FinishedAt, AudibleFinished: audibleFinished, Reason: why,
				})
				continue
			}
			out.Reads = append(out.Reads, readDateDTO{
				ReadID: id, ASIN: c.ASIN, Title: c.Title, Author: c.Author, Slug: c.Slug, UserBookID: cur.UserBookID,
				Started: cur.StartedAt, Finished: cur.FinishedAt, NewStarted: started, NewFinished: finished, Changes: changes,
			})
		}
	}
	return out, nil
}

func (s *Server) handleReadDatePreview(w http.ResponseWriter, r *http.Request) {
	p, err := s.readDatePreview(r.Context())
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

type readDateRequest struct {
	Reads []struct {
		ReadID      int64  `json:"readId"`
		Started     string `json:"started"`
		Finished    string `json:"finished"`
		NewStarted  string `json:"newStarted"`
		NewFinished string `json:"newFinished"`
	} `json:"reads"`
}

// handleQueueReadDateFixes queues the changes the user confirmed, and only
// those: each must still be proposed, from the same dates to the same
// ones, or it is skipped.
func (s *Server) handleQueueReadDateFixes(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err)
		return
	}
	var req readDateRequest
	if e := decodeJSONBodyUpTo(w, r, &req, 256<<10); e != nil {
		writeError(w, e.status, e.err)
		return
	}
	if len(req.Reads) == 0 {
		writeError(w, http.StatusBadRequest, errors.New("choose at least one read"))
		return
	}
	if len(req.Reads) > maxReadDateBatch {
		writeError(w, http.StatusBadRequest, fmt.Errorf("choose at most %d reads at a time", maxReadDateBatch))
		return
	}
	p, err := s.readDatePreview(r.Context())
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	now := map[int64]readDateDTO{}
	for _, d := range p.Reads {
		now[d.ReadID] = d
	}
	var fixes []state.ReadDateFix
	var out editionFixResponse
	seen := map[int64]bool{}
	for _, b := range req.Reads {
		c, ok := now[b.ReadID]
		if !ok || seen[b.ReadID] || c.Started != b.Started || c.Finished != b.Finished || c.NewStarted != b.NewStarted || c.NewFinished != b.NewFinished {
			out.Skipped++
			continue
		}
		seen[b.ReadID] = true
		fixes = append(fixes, state.ReadDateFix{
			ReadID: c.ReadID, ASIN: c.ASIN, Title: c.Title, Author: c.Author, UserBookID: c.UserBookID,
			PrevStarted: c.Started, PrevFinished: c.Finished, NewStarted: c.NewStarted, NewFinished: c.NewFinished,
		})
	}
	added, err := s.store.QueueReadDateFixes(fixes)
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

type readDateFixesDTO struct {
	Items      []readDateDTO `json:"items"`
	Queued     int           `json:"queued"`
	Running    int           `json:"running"`
	Done       int           `json:"done"`
	Unverified int           `json:"unverified"`
	Skipped    int           `json:"skipped"`
	Failed     int           `json:"failed"`
	Restored   int           `json:"restored"`
	// PendingSync counts dates a sync couldn't set, which the next sync
	// tries again.
	PendingSync int `json:"pendingSync"`
}

func (s *Server) handleReadDateFixes(w http.ResponseWriter, r *http.Request) {
	fixes, err := s.store.ReadDateFixes()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	pending, err := s.store.PendingReadDatesList()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	out := readDateFixesDTO{Items: make([]readDateDTO, 0, len(fixes)), PendingSync: len(pending)}
	for _, f := range fixes {
		out.Items = append(out.Items, readDateDTO{
			ReadID: f.ReadID, ASIN: f.ASIN, Title: f.Title, Author: f.Author, UserBookID: f.UserBookID,
			Started: f.PrevStarted, Finished: f.PrevFinished, NewStarted: f.NewStarted, NewFinished: f.NewFinished,
			Status: f.Status, Message: f.Message,
		})
		switch f.Status {
		case state.DatesQueued:
			out.Queued++
		case state.DatesRunning:
			out.Running++
		case state.DatesDone:
			out.Done++
		case state.DatesUnverified:
			out.Unverified++
		case state.DatesSkipped:
			out.Skipped++
		case state.DatesFailed:
			out.Failed++
		case state.DatesRestored:
			out.Restored++
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleCancelReadDateFixes(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err)
		return
	}
	n, err := s.store.CancelReadDateFixes()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"cancelled": n})
}

func (s *Server) handleClearReadDateFixes(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err)
		return
	}
	if err := s.store.ClearFinishedReadDateFixes(); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// runNextReadDateFix runs the next queued change and reports whether there
// was one. It reports none when the change had to wait for the local
// database, so the worker pauses rather than spinning.
func (s *Server) runNextReadDateFix(ctx context.Context) bool {
	f, err := s.store.NextReadDateFix()
	if err != nil {
		slog.Error("read read date fixes", "error", err)
		return false
	}
	if f == nil {
		return false
	}
	id := f.ReadID
	status, message, wait := "", "", false
	err = s.exclusive(ctx, func() error {
		cur, err := s.store.ReadDateFixFor(id)
		if err != nil {
			wait, message = true, fmt.Sprintf("Waiting to retry (database error: %v)", err)
			return nil
		}
		if cur == nil || cur.Status != state.DatesRunning {
			return nil // dropped meanwhile
		}
		release, busy := s.claimBook(cur.ASIN, "dates")
		if busy != "" {
			status, message = state.DatesFailed, "Skipped: the book was busy. Try again."
			return nil
		}
		defer release()
		status, message, wait = s.setDates(hardcover.WithBackground(ctx), *cur)
		return nil
	})
	if err != nil {
		if ctx.Err() != nil {
			return true // shutting down: requeued at start
		}
		status, message = state.DatesFailed, err.Error()
	}
	switch {
	case wait:
		slog.Warn("read date fix waits for the database", "read_id", id, "error", message)
		saveQueue(strconv.FormatInt(id, 10), "requeue read date fix", func() error { return s.store.FinishReadDateFix(id, state.DatesQueued, message) })
		return false
	case status != "":
		saveQueue(strconv.FormatInt(id, 10), "record read date fix", func() error { return s.store.FinishReadDateFix(id, status, message) })
	}
	return true
}

// Messages a fix can end with.
const (
	msgAlreadySet  = "Skipped: it already had these dates"
	msgChanged     = "Skipped: its dates changed on Hardcover"
	msgMoved       = "Skipped: the read is on another book now"
	msgGone        = "Skipped: the read is gone"
	msgCheckLater  = "Hardcover didn't answer whether it changed. Checking again shortly."
	msgPutBackLost = "Hardcover didn't answer whether it was put back. Press Put back again."
)

// setDates changes one read's dates, if it still has the dates the user
// saw. Before writing it records that it is about to, so a fix that finds
// the new dates already there can tell its own write (done) from the
// user's (skipped, and nothing to put back). A write Hardcover can't
// confirm either way stays unverified, with its earlier dates, and is
// checked again later.
func (s *Server) setDates(ctx context.Context, f state.ReadDateFix) (status, message string, wait bool) {
	rb, err := s.store.ReviewBook(f.ASIN)
	if err != nil {
		return "", fmt.Sprintf("Waiting to retry (database error: %v)", err), true
	}
	if rb != nil && rb.Decision == state.DecisionNotWanted && !f.WriteAttempted {
		return state.DatesSkipped, "Skipped: marked Not wanted", false
	}
	d, err := s.dater()
	if err != nil {
		if f.WriteAttempted {
			return state.DatesUnverified, msgCheckLater, false
		}
		return state.DatesFailed, err.Error(), false
	}
	read := func() (hardcover.ReadDates, bool, error) {
		m, err := d.ReadDatesFor(ctx, []int64{f.ReadID})
		r, ok := m[f.ReadID]
		return r, ok, err
	}
	isNew := func(r hardcover.ReadDates) bool { return r.StartedAt == f.NewStarted && r.FinishedAt == f.NewFinished }
	cur, ok, err := read()
	switch {
	case err != nil && f.WriteAttempted:
		return state.DatesUnverified, msgCheckLater, false
	case err != nil:
		return state.DatesFailed, fmt.Sprintf("Couldn't reach Hardcover (%v)", err), false
	case !ok:
		return state.DatesSkipped, msgGone, false
	case f.UserBookID != 0 && cur.UserBookID != f.UserBookID:
		return state.DatesSkipped, msgMoved, false
	case isNew(cur) && f.WriteAttempted:
		return state.DatesDone, "", false
	case isNew(cur):
		return state.DatesSkipped, msgAlreadySet, false
	case cur.StartedAt != f.PrevStarted || cur.FinishedAt != f.PrevFinished:
		return state.DatesSkipped, msgChanged, false
	case f.NewStarted != "" && f.NewFinished != "" && f.NewStarted > f.NewFinished:
		return state.DatesSkipped, reviewConflict, false
	}
	if err := s.store.MarkReadDateWriteAttempted(f.ReadID); err != nil {
		return "", fmt.Sprintf("Waiting to retry (database error: %v)", err), true
	}
	if err := d.SetReadDateStrings(ctx, f.ReadID, f.NewStarted, f.NewFinished); err != nil {
		// An error doesn't prove the write didn't land: look again.
		cur, ok, rerr := read()
		switch {
		case rerr != nil:
			return state.DatesUnverified, msgCheckLater, false
		case ok && isNew(cur):
			return state.DatesDone, "", false
		}
		return state.DatesFailed, fmt.Sprintf("Hardcover didn't change it (%v)", err), false
	}
	return state.DatesDone, "", false
}

// handlePutBackReadDates restores a changed read's earlier dates, if it
// still has the dates the fix set. A fix still unverified can be put back
// too: whichever dates it has, the earlier ones are the goal.
func (s *Server) handlePutBackReadDates(w http.ResponseWriter, r *http.Request) {
	if err := checkSameOrigin(r); err != nil {
		writeError(w, http.StatusForbidden, err)
		return
	}
	id, err := strconv.ParseInt(r.PathValue("readID"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, errors.New("unknown read"))
		return
	}
	d, err := s.dater()
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, err)
		return
	}
	var outcome *apiError
	run := func() error {
		f, err := s.store.ReadDateFixFor(id)
		if err != nil {
			outcome = fail(http.StatusInternalServerError, "%v", err)
			return nil
		}
		if f == nil || (f.Status != state.DatesDone && f.Status != state.DatesUnverified) {
			outcome = fail(http.StatusConflict, "nothing to put back")
			return nil
		}
		release, busy := s.claimBook(f.ASIN, "dates")
		if busy != "" {
			outcome = fail(http.StatusConflict, "%v", busyError(busy))
			return nil
		}
		defer release()
		read := func() (hardcover.ReadDates, bool, error) {
			m, err := d.ReadDatesFor(r.Context(), []int64{id})
			c, ok := m[id]
			return c, ok, err
		}
		isPrev := func(c hardcover.ReadDates) bool {
			return c.StartedAt == f.PrevStarted && c.FinishedAt == f.PrevFinished
		}
		cur, ok, err := read()
		switch {
		case err != nil:
			outcome = fail(http.StatusBadGateway, "Couldn't reach Hardcover (%v)", err)
			return nil
		case !ok:
			outcome = fail(http.StatusConflict, "the read is gone from Hardcover")
			return nil
		case f.UserBookID != 0 && cur.UserBookID != f.UserBookID:
			outcome = fail(http.StatusConflict, "the read is on another book now, so it was left as it is")
			return nil
		case isPrev(cur):
			// Already back (or an unverified write never landed).
		case cur.StartedAt != f.NewStarted || cur.FinishedAt != f.NewFinished:
			outcome = fail(http.StatusConflict, "its dates were changed on Hardcover since, so they were left as they are")
			return nil
		default:
			if err := d.SetReadDateStrings(r.Context(), id, f.PrevStarted, f.PrevFinished); err != nil {
				cur, ok, rerr := read()
				switch {
				case rerr != nil:
					// Unknown either way: the fix keeps its earlier dates,
					// so Put back can be pressed again.
					saveQueue(strconv.FormatInt(id, 10), "record put back", func() error {
						return s.store.FinishReadDateFix(id, f.Status, msgPutBackLost)
					})
					outcome = fail(http.StatusBadGateway, "%s", msgPutBackLost)
					return nil
				case !ok || !isPrev(cur):
					outcome = fail(http.StatusBadGateway, "Hardcover didn't put it back (%v)", err)
					return nil
				}
			}
		}
		if err := s.store.FinishReadDateFix(id, state.DatesRestored, ""); err != nil {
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
