package sync

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/kbuechl/audible-hardcover-sync/internal/hardcover"
	"github.com/kbuechl/audible-hardcover-sync/internal/state"
)

// maxPendingDateAttempts is how many syncs try a saved date change before
// it is dropped (and logged), so one read Hardcover keeps refusing can't
// cost every sync a request forever.
const maxPendingDateAttempts = 10

// dateText is the date Hardcover stores for t, "" for none.
func dateText(t *time.Time) string {
	if t == nil {
		return ""
	}
	return hardcover.CalendarDate(*t)
}

// savePendingDates records a date change a sync couldn't make, for the
// next sync to try again.
func savePendingDates(d Deps, p state.PendingReadDates, cause error) {
	if d.Store == nil {
		return
	}
	p.CreatedAt = now()
	p.LastError = cause.Error()
	if err := d.Store.AddPendingReadDates(p); err != nil {
		slog.Error("save read dates to retry", "asin", p.ASIN, "error", err)
	}
}

// retryPendingDates tries the date changes earlier syncs couldn't make. It
// only replaces a date that is empty or the day of the original write
// (Hardcover's doing), so a date the user set since stays as it is. A
// failure is kept for the next sync, up to maxPendingDateAttempts.
func retryPendingDates(ctx context.Context, d Deps) {
	if d.Store == nil {
		return
	}
	list, err := d.Store.PendingReadDatesList()
	if err != nil {
		slog.Error("read read dates to retry", "error", err)
		return
	}
	for _, p := range list {
		if ctx.Err() != nil {
			return
		}
		readID, done, err := retryPendingDate(ctx, d, p)
		if errors.Is(err, hardcover.ErrDailyQuotaExhausted) {
			return
		}
		if err == nil || done {
			if derr := d.Store.DropPendingReadDates(p.ID); derr != nil {
				slog.Error("drop read dates retried", "asin", p.ASIN, "error", derr)
			}
			continue
		}
		if p.Attempts+1 >= maxPendingDateAttempts {
			slog.Warn("giving up on read dates after repeated failures", "asin", p.ASIN, "read_id", readID, "error", err)
			if derr := d.Store.DropPendingReadDates(p.ID); derr != nil {
				slog.Error("drop read dates retried", "asin", p.ASIN, "error", derr)
			}
			continue
		}
		slog.Warn("read dates still not set, will retry", "asin", p.ASIN, "read_id", readID, "error", err)
		if derr := d.Store.RetryPendingReadDatesLater(p.ID, readID, err.Error()); derr != nil {
			slog.Error("save read dates to retry", "asin", p.ASIN, "error", derr)
		}
	}
}

// retryPendingDate makes one saved change. done reports that nothing is
// left to do (set, or no longer wanted), even with an error.
func retryPendingDate(ctx context.Context, d Deps, p state.PendingReadDates) (readID int64, done bool, err error) {
	readID = p.ReadID
	if readID == 0 {
		// Only a book the sync had just added is saved without a read, so
		// every read on it is the app's: the newest is the one Hardcover
		// added for the Read status.
		ids, err := d.Hardcover.ReadIDs(ctx, p.UserBookID)
		if err != nil {
			return 0, false, err
		}
		if readID = newestRead(ids); readID == 0 {
			return 0, true, nil // nothing to date (removed meanwhile)
		}
	}
	m, err := d.Hardcover.ReadDatesFor(ctx, []int64{readID})
	if err != nil {
		return readID, false, err
	}
	cur, ok := m[readID]
	if !ok || (p.UserBookID != 0 && cur.UserBookID != p.UserBookID) {
		return readID, true, nil // gone, or no longer this book's
	}
	days := hardcover.WriteDays(p.CreatedAt)
	replaceable := func(date string) bool { return date == "" || slices.Contains(days, date) }
	started, finished := cur.StartedAt, cur.FinishedAt
	if replaceable(cur.FinishedAt) {
		finished = p.Finished
	}
	if !p.KeepStart && replaceable(cur.StartedAt) {
		started = p.Started
	}
	if started != "" && finished != "" && started > finished {
		slog.Warn("read dates left as they are: the start would come after the finish", "asin", p.ASIN, "read_id", readID)
		return readID, true, nil
	}
	if started == cur.StartedAt && finished == cur.FinishedAt {
		return readID, true, nil
	}
	if err := d.Hardcover.SetReadDateStrings(ctx, readID, started, finished); err != nil {
		return readID, false, err
	}
	slog.Info("set read dates a past sync couldn't", "asin", p.ASIN, "read_id", readID)
	return readID, true, nil
}
