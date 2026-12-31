package sync

import (
	"slices"
	"testing"
	"time"

	"github.com/kbuechl/audible-hardcover-sync/internal/audible"
	"github.com/kbuechl/audible-hardcover-sync/internal/hardcover"
	"github.com/kbuechl/audible-hardcover-sync/internal/state"
)

var allModes = []string{ModeAll, ModeSkipShared, ModeConfirmShared, ModeConfirmAll}

func TestAllowed_KidsSharedNeverSyncs(t *testing.T) {
	item := audible.LibraryItem{ASIN: "K", KidsShared: true}
	for _, mode := range allModes {
		for _, rb := range []*state.ReviewBook{nil, {}, {Decision: state.DecisionSync}, {Decision: state.DecisionNotWanted}} {
			if allowed(mode, item, rb) {
				t.Errorf("allowed(%s, kids-shared, %+v) = true, want false", mode, rb)
			}
		}
	}
}

func TestWaiting_KidsSharedNeverWaits(t *testing.T) {
	for _, mode := range allModes {
		for _, shared := range []bool{false, true} {
			b := state.ReviewBook{ASIN: "K", Shared: shared, KidsShared: true}
			if Waiting(mode, b) {
				t.Errorf("Waiting(%s, shared=%v, kids-shared) = true, want false", mode, shared)
			}
			b.KidsShared = false
			if got, want := Waiting(mode, b), Held(mode, shared, state.DecisionNone); got != want {
				t.Errorf("Waiting(%s, shared=%v) = %v, want Held's %v", mode, shared, got, want)
			}
		}
	}
}

func TestRun_KidsSharedNewBookGetsNoWrites(t *testing.T) {
	for _, mode := range allModes {
		t.Run(mode, func(t *testing.T) {
			fh := newFakeHardcover()
			fh.byASIN = map[string]int64{"K1": 777}
			store := newTestStore(t)
			items := []audible.LibraryItem{{ASIN: "K1", Title: "Kid book", IsFinished: true, PercentComplete: 100, KidsShared: true}}
			res := runMode(t, mode, items, fh, store, &fakeNotifier{})
			if res.Skipped != 1 || res.KidsShared != 1 || res.Waiting != 0 || res.Synced != 0 {
				t.Errorf("Result = %+v, want Skipped 1 KidsShared 1", res)
			}
			if len(fh.inserted) != 0 {
				t.Errorf("inserted %v, want none", fh.inserted)
			}
			if bs, _ := store.Get("K1"); bs != nil {
				t.Errorf("kids-profile book got sync state %+v", bs)
			}
			rb, _ := store.ReviewBook("K1")
			if rb == nil || !rb.KidsShared || rb.Decision != state.DecisionNone {
				t.Errorf("review row = %+v, want kids-shared and undecided", rb)
			}
		})
	}
}

func TestRun_KidsSharedSyncedBookIsLeftAlone(t *testing.T) {
	// Synced earlier, then shared with a kids profile and listened to
	// further: Hardcover keeps what it has and gets nothing new.
	fh := newFakeHardcover()
	fh.byASIN = map[string]int64{"K1": 777}
	fh.userBooks[777] = hardcover.UserBook{ID: 50, StatusID: hardcover.StatusCurrentlyReading}
	store := newTestStore(t)
	if err := store.Upsert(state.BookState{ASIN: "K1", Status: state.StatusInProgress, PercentComplete: 20, HardcoverBookID: int64Ptr(777)}); err != nil {
		t.Fatal(err)
	}
	if err := store.SeeReviewBook(state.ReviewBook{ASIN: "K1", Status: state.StatusInProgress}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetDecision([]string{"K1"}, state.DecisionSync); err != nil {
		t.Fatal(err)
	}
	items := []audible.LibraryItem{{ASIN: "K1", IsFinished: true, PercentComplete: 100, RuntimeSeconds: 3600, KidsShared: true}}
	res := runMode(t, ModeAll, items, fh, store, &fakeNotifier{})
	if res.Skipped != 1 || res.KidsShared != 1 || res.Synced != 0 {
		t.Errorf("Result = %+v, want Skipped 1 KidsShared 1", res)
	}
	if len(fh.inserted) != 0 || len(fh.progress) != 0 || len(fh.statusUpdates) != 0 || len(fh.reads) != 0 {
		t.Errorf("wrote to Hardcover: inserted %v progress %v status %v reads %v", fh.inserted, fh.progress, fh.statusUpdates, fh.reads)
	}
	if _, ok := fh.userBooks[777]; !ok {
		t.Error("existing Hardcover entry was removed")
	}
	if d := storedDecision(t, store, "K1"); d != state.DecisionSync {
		t.Errorf("decision = %q, want Sync kept", d)
	}
}

func TestRun_KidsSharedBookIsNotDated(t *testing.T) {
	fa := &fakeAudible{items: []audible.LibraryItem{
		{ASIN: "K1", IsFinished: true, PercentComplete: 100, KidsShared: true},
		{ASIN: "A1", IsFinished: true, PercentComplete: 100},
	}}
	fh := newFakeHardcover()
	fh.byASIN = map[string]int64{"K1": 777, "A1": 888}
	store := newTestStore(t)
	if _, err := Run(t.Context(), Deps{Audible: datedAudible{fa}, Hardcover: fh, Store: store, Notifier: &fakeNotifier{}, MatchConfidence: 0.95}); err != nil {
		t.Fatal(err)
	}
	for _, batch := range fa.asked {
		if slices.Contains(batch, "K1") {
			t.Errorf("looked up the kids-profile book's listening date: %v", fa.asked)
		}
	}
	if _, ok := fh.inserted[888]; !ok {
		t.Error("the other book did not sync")
	}
}

func TestRun_UnsharedFromKidsProfileSyncsAgain(t *testing.T) {
	fh := newFakeHardcover()
	fh.byASIN = map[string]int64{"K1": 777}
	store := newTestStore(t)
	finished := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	item := audible.LibraryItem{ASIN: "K1", IsFinished: true, PercentComplete: 100, FinishedAt: &finished, KidsShared: true}
	runMode(t, ModeAll, []audible.LibraryItem{item}, fh, store, &fakeNotifier{})
	if len(fh.inserted) != 0 {
		t.Fatalf("inserted %v while kids-shared", fh.inserted)
	}
	item.KidsShared = false
	res := runMode(t, ModeAll, []audible.LibraryItem{item}, fh, store, &fakeNotifier{})
	if res.Synced != 1 || res.KidsShared != 0 {
		t.Errorf("Result = %+v, want Synced 1 once unshared", res)
	}
	if _, ok := fh.inserted[777]; !ok {
		t.Error("book did not sync after it was unshared")
	}
}
