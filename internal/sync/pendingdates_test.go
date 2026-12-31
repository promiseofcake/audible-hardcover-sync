package sync

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/kbuechl/audible-hardcover-sync/internal/audible"
	"github.com/kbuechl/audible-hardcover-sync/internal/hardcover"
	"github.com/kbuechl/audible-hardcover-sync/internal/state"
)

func TestRun_FailedDateWriteIsSavedForTheNextSync(t *testing.T) {
	fh := newFakeHardcover()
	fh.insertRead = true
	fh.datesErr = errors.New("hardcover is down")
	store := newTestStore(t)
	runA1(t, fh, store, audible.LibraryItem{ASIN: "A1", IsFinished: true, PercentComplete: 100, FinishedAt: ptrTime("2025-03-09T22:10:00Z")})
	list, err := store.PendingReadDatesList()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("pending = %+v, want one", list)
	}
	p := list[0]
	if p.ASIN != "A1" || p.ReadID != 9001 || p.Finished != "2025-03-09" || p.Started != "" || p.KeepStart || p.UserBookID == 0 {
		t.Errorf("pending = %+v", p)
	}
}

func TestRun_UnlistedReadIsSavedForTheNextSync(t *testing.T) {
	fh := newFakeHardcover() // the insert's response lists no read
	store := newTestStore(t)
	runA1(t, fh, store, audible.LibraryItem{ASIN: "A1", IsFinished: true, PercentComplete: 100, FinishedAt: ptrTime("2025-03-09T22:10:00Z")})
	list, _ := store.PendingReadDatesList()
	if len(list) != 1 || list[0].ReadID != 0 || list[0].Finished != "2025-03-09" {
		t.Fatalf("pending = %+v, want one without a read", list)
	}
}

func TestRetryPendingDates(t *testing.T) {
	written := time.Date(2026, 12, 30, 20, 0, 0, 0, time.UTC) // the sync day
	for _, tc := range []struct {
		name     string
		pending  state.PendingReadDates
		cur      hardcover.ReadDates
		readIDs  []int64
		datesErr error
		want     *[2]string // nil: no write
		left     int        // pending rows after
	}{
		{"sets the sync-day dates", state.PendingReadDates{ReadID: 1, Finished: "2025-03-09"},
			hardcover.ReadDates{ID: 1, UserBookID: 50, StartedAt: "2026-12-30", FinishedAt: "2026-12-30"}, nil, nil, &[2]string{"", "2025-03-09"}, 0},
		{"keeps a date the user set", state.PendingReadDates{ReadID: 1, Finished: "2025-03-09"},
			hardcover.ReadDates{ID: 1, UserBookID: 50, FinishedAt: "2025-01-01"}, nil, nil, nil, 0},
		{"keeps the start of a read finished in place", state.PendingReadDates{ReadID: 1, Finished: "2025-03-09", KeepStart: true},
			hardcover.ReadDates{ID: 1, UserBookID: 50, StartedAt: "2025-02-01", FinishedAt: "2026-12-30"}, nil, nil, &[2]string{"2025-02-01", "2025-03-09"}, 0},
		{"never puts the start after the finish", state.PendingReadDates{ReadID: 1, Finished: "2025-03-09", KeepStart: true},
			hardcover.ReadDates{ID: 1, UserBookID: 50, StartedAt: "2025-06-01", FinishedAt: "2026-12-30"}, nil, nil, nil, 0},
		{"finds the read of a new entry", state.PendingReadDates{Finished: "2025-03-09"},
			hardcover.ReadDates{ID: 7, UserBookID: 50, FinishedAt: "2026-12-30"}, []int64{3, 7}, nil, &[2]string{"", "2025-03-09"}, 0},
		{"drops a read moved to another book", state.PendingReadDates{ReadID: 1, Finished: "2025-03-09"},
			hardcover.ReadDates{ID: 1, UserBookID: 99, FinishedAt: "2026-12-30"}, nil, nil, nil, 0},
		{"keeps a failure for the next sync", state.PendingReadDates{ReadID: 1, Finished: "2025-03-09"},
			hardcover.ReadDates{ID: 1, UserBookID: 50, FinishedAt: "2026-12-30"}, nil, errors.New("down"), nil, 1},
		{"gives up after repeated failures", state.PendingReadDates{ReadID: 1, Finished: "2025-03-09", Attempts: maxPendingDateAttempts - 1},
			hardcover.ReadDates{ID: 1, UserBookID: 50, FinishedAt: "2026-12-30"}, nil, errors.New("down"), nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newTestStore(t)
			p := tc.pending
			p.ASIN, p.UserBookID, p.CreatedAt = "A1", 50, written
			if err := store.AddPendingReadDates(p); err != nil {
				t.Fatal(err)
			}
			for i := 0; i < tc.pending.Attempts; i++ {
				list, _ := store.PendingReadDatesList()
				store.RetryPendingReadDatesLater(list[0].ID, p.ReadID, "x")
			}
			fh := newFakeHardcover()
			fh.readDates = map[int64]hardcover.ReadDates{tc.cur.ID: tc.cur}
			fh.existingReads = map[int64][]int64{50: tc.readIDs}
			fh.datesErr = tc.datesErr
			retryPendingDates(context.Background(), Deps{Hardcover: fh, Store: store})
			got, wrote := fh.setDates[tc.cur.ID]
			switch {
			case tc.want == nil && wrote:
				t.Errorf("wrote %v, want no write", got)
			case tc.want != nil && (!wrote || got != *tc.want):
				t.Errorf("wrote %v (%v), want %v", got, wrote, *tc.want)
			}
			if list, _ := store.PendingReadDatesList(); len(list) != tc.left {
				t.Errorf("pending left = %+v, want %d", list, tc.left)
			}
		})
	}
}
