package webui

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/kbuechl/audible-hardcover-sync/internal/app"
	"github.com/kbuechl/audible-hardcover-sync/internal/audible"
	"github.com/kbuechl/audible-hardcover-sync/internal/hardcover"
	"github.com/kbuechl/audible-hardcover-sync/internal/state"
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
	Status      string `json:"status,omitempty"`
	Message     string `json:"message,omitempty"`
}

type readDatePreview struct {
	Reads      []readDateDTO `json:"reads"`
	BatchLimit int           `json:"batchLimit"`
}

// syncDays are the dates a write made at t can carry on Hardcover: its
// day in UTC and in the server's time zone.
func syncDays(t time.Time) []string {
	return []string{t.UTC().Format(time.DateOnly), t.Local().Format(time.DateOnly)}
}

// proposeDates works out a read's new dates, and whether they differ: the
// finish date becomes Audible's when the read has none or has the sync
// day, and none when Audible has none and the read has the sync day; a
// start date that is the sync day becomes none. Any other date is left,
// since the user may have set it.
func proposeDates(cur hardcover.ReadDates, days []string, audibleFinished string) (started, finished string, changed bool) {
	started, finished = cur.StartedAt, cur.FinishedAt
	onSyncDay := func(d string) bool { return d != "" && slices.Contains(days, d) }
	switch {
	case audibleFinished != "" && (cur.FinishedAt == "" || onSyncDay(cur.FinishedAt)):
		finished = audibleFinished
	case audibleFinished == "" && onSyncDay(cur.FinishedAt):
		finished = ""
	}
	if onSyncDay(cur.StartedAt) && cur.StartedAt != finished {
		started = ""
	}
	// A start after the new finish is the sync day's doing too.
	if started != "" && finished != "" && started > finished && onSyncDay(started) {
		started = ""
	}
	return started, finished, started != cur.StartedAt || finished != cur.FinishedAt
}

// readDatePreview lists the reads the app created on books Audible shows
// as finished whose dates Fix read dates would change. It reads Audible's
// library and the reads' dates on Hardcover once each.
func (s *Server) readDatePreview(ctx context.Context) (readDatePreview, error) {
	out := readDatePreview{Reads: []readDateDTO{}, BatchLimit: maxReadDateBatch}
	cands, err := s.store.ReadDateCandidates()
	if err != nil {
		return out, err
	}
	busy := map[int64]bool{}
	fixes, err := s.store.ReadDateFixes()
	if err != nil {
		return out, err
	}
	for _, f := range fixes {
		if f.Status == state.DatesQueued || f.Status == state.DatesRunning {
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
	lib, err := s.audibleLibrary(ctx)
	if err != nil {
		return out, fmt.Errorf("couldn't read your Audible library: %w", err)
	}
	finishedOn := map[string]string{}
	isFinished := map[string]bool{}
	for _, it := range lib {
		isFinished[it.ASIN] = it.IsFinished || it.FinishedAt != nil
		if it.FinishedAt != nil {
			finishedOn[it.ASIN] = it.FinishedAt.Local().Format(time.DateOnly)
		}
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
		if c.NotWanted || !isFinished[c.ASIN] {
			continue
		}
		for _, id := range c.ReadIDs {
			cur, ok := dates[id]
			if !ok || seen[id] || busy[id] {
				continue
			}
			seen[id] = true
			started, finished, changed := proposeDates(cur, syncDays(c.At), finishedOn[c.ASIN])
			if !changed {
				continue
			}
			out.Reads = append(out.Reads, readDateDTO{
				ReadID: id, ASIN: c.ASIN, Title: c.Title, Author: c.Author, Slug: c.Slug, UserBookID: cur.UserBookID,
				Started: cur.StartedAt, Finished: cur.FinishedAt, NewStarted: started, NewFinished: finished,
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
	Items    []readDateDTO `json:"items"`
	Queued   int           `json:"queued"`
	Running  int           `json:"running"`
	Done     int           `json:"done"`
	Skipped  int           `json:"skipped"`
	Failed   int           `json:"failed"`
	Restored int           `json:"restored"`
}

func (s *Server) handleReadDateFixes(w http.ResponseWriter, r *http.Request) {
	fixes, err := s.store.ReadDateFixes()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	out := readDateFixesDTO{Items: make([]readDateDTO, 0, len(fixes))}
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

// setDates changes one read's dates, if it still has the dates the user
// saw. Running it again is safe: a read already on its new dates is done.
func (s *Server) setDates(ctx context.Context, f state.ReadDateFix) (status, message string, wait bool) {
	rb, err := s.store.ReviewBook(f.ASIN)
	if err != nil {
		return "", fmt.Sprintf("Waiting to retry (database error: %v)", err), true
	}
	if rb != nil && rb.Decision == state.DecisionNotWanted {
		return state.DatesSkipped, "Skipped: marked Not wanted", false
	}
	d, err := s.dater()
	if err != nil {
		return state.DatesFailed, err.Error(), false
	}
	read := func() (hardcover.ReadDates, bool, error) {
		m, err := d.ReadDatesFor(ctx, []int64{f.ReadID})
		r, ok := m[f.ReadID]
		return r, ok, err
	}
	cur, ok, err := read()
	switch {
	case err != nil:
		return state.DatesFailed, fmt.Sprintf("Couldn't reach Hardcover (%v)", err), false
	case !ok:
		return state.DatesSkipped, "Skipped: the read is gone", false
	case cur.StartedAt == f.NewStarted && cur.FinishedAt == f.NewFinished:
		return state.DatesDone, "", false
	case cur.StartedAt != f.PrevStarted || cur.FinishedAt != f.PrevFinished:
		return state.DatesSkipped, "Skipped: its dates changed on Hardcover", false
	}
	if err := d.SetReadDateStrings(ctx, f.ReadID, f.NewStarted, f.NewFinished); err != nil {
		// An error doesn't prove the write didn't land: look again.
		if cur, ok, rerr := read(); rerr == nil && ok && cur.StartedAt == f.NewStarted && cur.FinishedAt == f.NewFinished {
			return state.DatesDone, "", false
		}
		return state.DatesFailed, fmt.Sprintf("Hardcover didn't change it (%v)", err), false
	}
	return state.DatesDone, "", false
}

// handlePutBackReadDates restores a changed read's earlier dates, if it
// still has the dates the fix set.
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
		if f == nil || f.Status != state.DatesDone {
			outcome = fail(http.StatusConflict, "nothing to put back")
			return nil
		}
		release, busy := s.claimBook(f.ASIN, "dates")
		if busy != "" {
			outcome = fail(http.StatusConflict, "%v", busyError(busy))
			return nil
		}
		defer release()
		m, err := d.ReadDatesFor(r.Context(), []int64{id})
		if err != nil {
			outcome = fail(http.StatusBadGateway, "Couldn't reach Hardcover (%v)", err)
			return nil
		}
		cur, ok := m[id]
		switch {
		case !ok:
			outcome = fail(http.StatusConflict, "the read is gone from Hardcover")
			return nil
		case cur.StartedAt == f.PrevStarted && cur.FinishedAt == f.PrevFinished:
			// Already back.
		case cur.StartedAt != f.NewStarted || cur.FinishedAt != f.NewFinished:
			outcome = fail(http.StatusConflict, "its dates were changed on Hardcover since, so they were left as they are")
			return nil
		default:
			if err := d.SetReadDateStrings(r.Context(), id, f.PrevStarted, f.PrevFinished); err != nil {
				outcome = fail(http.StatusBadGateway, "Hardcover didn't put it back (%v)", err)
				return nil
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
