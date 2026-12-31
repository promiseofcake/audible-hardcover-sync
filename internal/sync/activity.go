package sync

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/kbuechl/audible-hardcover-sync/internal/audible"
	"github.com/kbuechl/audible-hardcover-sync/internal/hardcover"
	"github.com/kbuechl/audible-hardcover-sync/internal/state"
)

// finishedPercent is how far into a book that has an Audible finish time
// counts as listened to the end: people stop before the credits, and mark
// the book finished later (checked on a real library, Dec 31 2026).
const finishedPercent = 95

// LastListener is implemented by an Audible client that can tell when
// books were last listened to. The sync uses it, when present, to date the
// books whose state changed; without it every book is undated.
type LastListener interface {
	LastListened(ctx context.Context, asins []string) (map[string]time.Time, error)
}

// nearlyFinished reports whether a book Audible still calls unfinished was
// heard to the end and has a finish time: finished for every purpose here.
func nearlyFinished(item audible.LibraryItem) bool {
	return !item.IsFinished && item.FinishedAt != nil && item.PercentComplete >= finishedPercent
}

// completionDate is the book's effective completion: when listening ended.
// Audible's finish time is when the book was marked finished, which can be
// months after the last listen; for a book heard to the end, the last
// listen is the completion. Nil when Audible has no finish time.
func completionDate(item audible.LibraryItem) *time.Time {
	if item.FinishedAt == nil {
		return nil
	}
	t := *item.FinishedAt
	if item.LastListened != nil && item.LastListened.Before(t) && item.PercentComplete >= finishedPercent {
		t = *item.LastListened
	}
	return &t
}

// observe works out the evidence an observation adds to prior: a newer
// effective completion, a reset back near the beginning after the last
// completion, and the raw times. hcCompleted is Hardcover's last finish,
// used as the completion when nothing was recorded yet (installs from
// before evidence was kept).
func observe(item audible.LibraryItem, status state.Status, prior *state.BookState, hcCompleted *time.Time) state.Evidence {
	var e state.Evidence
	e.MarkedAt = item.FinishedAt
	e.LastListenedAt = item.LastListened
	var last *time.Time
	if prior != nil {
		last = prior.CompletedAt
	}
	if status == state.StatusFinished {
		// Without a last-listened time a finish time may be a late mark:
		// it starts the record but never moves a known completion later.
		if c := completionDate(item); c != nil && (last == nil || (item.LastListened != nil && c.After(*last))) {
			e.CompletedAt = c
			last = c
		}
	}
	if last == nil {
		last = hcCompleted
	}
	if status == state.StatusInProgress && last != nil && item.PercentComplete <= relistenRestartPercent &&
		(prior == nil || prior.ResetSeenAt == nil) && item.LastListened != nil && item.LastListened.After(*last) {
		e.ResetSeenAt = item.LastListened
	}
	return e
}

// apply copies the non-nil fields of e onto bs, as RecordEvidence stores them.
func apply(bs *state.BookState, e state.Evidence) {
	for _, f := range []struct {
		dst **time.Time
		src *time.Time
	}{
		{&bs.CompletedAt, e.CompletedAt}, {&bs.MarkedAt, e.MarkedAt}, {&bs.ResetSeenAt, e.ResetSeenAt},
		{&bs.LastListenedAt, e.LastListenedAt}, {&bs.BaselineAt, e.BaselineAt},
	} {
		if f.src != nil {
			*f.dst = f.src
		}
	}
}

// recordEvidence stores e for asin; a failure is only logged.
func recordEvidence(d Deps, asin string, e state.Evidence, clearReset bool) {
	if err := d.Store.RecordEvidence(asin, e, clearReset); err != nil {
		slog.Error("record listening evidence", "asin", asin, "error", err)
	}
}

// hold leaves a book's activity for a person: nothing is written to
// Hardcover and its synced state stays as it was, so the next sync looks
// again. A failure to record the reason is only logged.
func hold(d Deps, item audible.LibraryItem, reason string) {
	slog.Info("left for review", "asin", item.ASIN, "title", item.Title, "reason", reason)
	if err := d.Store.Hold(item.ASIN, reason); err != nil {
		slog.Error("record held activity", "asin", item.ASIN, "error", err)
	}
}

// release drops a book from the held list once its state moves on.
func release(d Deps, asin string) {
	if err := d.Store.Release(asin); err != nil {
		slog.Error("release held activity", "asin", asin, "error", err)
	}
}

// changedSince reports whether the book's observed state differs from what
// was last synced, so it needs a date.
func changedSince(item audible.LibraryItem, status state.Status, prior *state.BookState) bool {
	if prior == nil || prior.Status != status || prior.PercentComplete != item.PercentComplete {
		return true
	}
	return item.FinishedAt != nil && (prior.MarkedAt == nil || !item.FinishedAt.Equal(*prior.MarkedAt))
}

// dateChanged returns the ASINs that must wait for a retry. A partial
// response proves nothing about missing entries, including later batches.
func dateChanged(ctx context.Context, d Deps, items []audible.LibraryItem) map[string]bool {
	ll, ok := d.Audible.(LastListener)
	if !ok {
		return nil
	}
	deferred := make(map[string]bool)
	var asins []string
	idx := map[string][]int{}
	for i, item := range items {
		status, _, started := desiredStatus(item)
		if !started {
			continue
		}
		prior, err := d.Store.Get(item.ASIN)
		if err != nil {
			deferred[item.ASIN] = true
			continue
		}
		if !changedSince(item, status, prior) {
			if importBaseline(prior, d.StartDate) {
				items[i].LastListened = prior.LastListenedAt
			}
			continue
		}
		if _, seen := idx[item.ASIN]; !seen {
			asins = append(asins, item.ASIN)
		}
		idx[item.ASIN] = append(idx[item.ASIN], i)
	}
	if len(asins) == 0 {
		return deferred
	}
	times, err := ll.LastListened(ctx, asins)
	if err != nil {
		slog.Error("date changed books", "books", len(asins), "error", err)
		for _, asin := range asins {
			if _, known := times[asin]; !known {
				deferred[asin] = true
			}
		}
	}
	for asin, t := range times {
		for _, i := range idx[asin] {
			t := t
			items[i].LastListened = &t
		}
	}
	return deferred
}

// An earlier cutoff can admit previously excluded activity. Never replay
// a matched book, even if its original baseline timestamp is still stored.
func importBaseline(prior *state.BookState, since *time.Time) bool {
	if since == nil || prior == nil || prior.BaselineAt == nil || prior.HardcoverBookID != nil || prior.Unmatched {
		return false
	}
	at := prior.LastListenedAt
	if prior.Status == state.StatusFinished {
		at = prior.CompletedAt
	}
	return at != nil && !at.Before(*since)
}

// startDateBaseline decides a book seen for the first time against the
// first-sync start date. It returns true when the book was handled (a
// baseline recorded, or held because it can't be dated) and must not sync.
func startDateBaseline(d Deps, item audible.LibraryItem, status state.Status) bool {
	if d.StartDate == nil {
		return false
	}
	activity := item.LastListened
	if status == state.StatusFinished {
		activity = completionDate(item)
	}
	if activity == nil {
		hold(d, item, "no listening date to compare with the start date")
		return true
	}
	if !activity.Before(*d.StartDate) {
		return false
	}
	if err := d.Store.Upsert(state.BookState{
		ASIN: item.ASIN, Title: item.Title, Author: item.Author, Status: status,
		PercentComplete: item.PercentComplete, CoverURL: item.CoverURL,
	}); err != nil {
		slog.Error("record baseline", "asin", item.ASIN, "error", err)
		return true
	}
	at := now()
	e := observe(item, status, nil, nil)
	e.BaselineAt = &at
	recordEvidence(d, item.ASIN, e, false)
	release(d, item.ASIN)
	slog.Info("baseline: activity before the start date", "asin", item.ASIN, "title", item.Title, "activity", activity.Format(time.DateOnly))
	return true
}

// Check the exact read being closed, including a tracked re-listen.
func closeOrder(read *hardcover.Read, completed *time.Time) (ok bool, reason string) {
	if completed == nil {
		return false, "finished on Audible with no finish time, so the read it closes is unknown"
	}
	if read == nil {
		return false, "finished on Audible, but Hardcover has no open read to close"
	}
	if read.StartedAt == nil {
		return false, "finished on Audible, but the open read on Hardcover has no start date"
	}
	if read.StartedAt.After(dayOf(*completed)) {
		return false, fmt.Sprintf("finished on Audible on %s, still reading elsewhere since %s",
			completed.Format(time.DateOnly), read.StartedAt.Format(time.DateOnly))
	}
	return true, ""
}

// dayOf is t's calendar day in UTC, to compare with Hardcover's dates.
func dayOf(t time.Time) time.Time {
	y, m, dd := t.UTC().Date()
	return time.Date(y, m, dd, 0, 0, 0, 0, time.UTC)
}

// alreadyRecorded reports whether Hardcover already has a finish on or
// after the day before completed: the completion is on Hardcover already,
// written by this app, another tool or by hand.
func alreadyRecorded(existing hardcover.UserBook, completed *time.Time) bool {
	return completed != nil && existing.LastReadDate != nil && !existing.LastReadDate.Before(dayOf(*completed).AddDate(0, 0, -1))
}
