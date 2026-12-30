package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/kbuechl/audible-hardcover-sync/internal/state"
)

func TestExclusive_WaitsForARunningSync(t *testing.T) {
	a := newTestApp(t, nil)
	a.running.Lock()
	go func() {
		time.Sleep(300 * time.Millisecond)
		a.running.Unlock()
	}()
	ran := false
	if err := a.Exclusive(context.Background(), func() error { ran = true; return nil }); err != nil || !ran {
		t.Fatalf("Exclusive() = %v, ran %v; want it to run once the sync ends", err, ran)
	}
}

func TestExclusive_GivesUpAfterMaxSyncWait(t *testing.T) {
	a := newTestApp(t, nil)
	old := maxSyncWait
	maxSyncWait = 250 * time.Millisecond
	t.Cleanup(func() { maxSyncWait = old })
	a.running.Lock()
	defer a.running.Unlock()
	err := a.Exclusive(context.Background(), func() error { t.Error("ran during a sync"); return nil })
	if !errors.Is(err, ErrSyncRunning) {
		t.Errorf("Exclusive() = %v, want ErrSyncRunning", err)
	}
}

func TestSetReviewDecision_WaitsForAWriteInFlight(t *testing.T) {
	// A sync's write transaction no longer makes Not wanted fail with
	// "database is locked".
	a := newTestApp(t, nil)
	if err := a.store.SeeReviewBook(state.ReviewBook{ASIN: "B1", Title: "Dune", FirstSeen: time.Now()}); err != nil {
		t.Fatal(err)
	}
	release, err := a.store.HoldWriteLockForTest()
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(300 * time.Millisecond)
		release()
	}()
	if err := a.SetReviewDecision([]string{"B1"}, "not_wanted"); err != nil {
		t.Errorf("SetReviewDecision() during a write = %v, want it to wait", err)
	}
}
