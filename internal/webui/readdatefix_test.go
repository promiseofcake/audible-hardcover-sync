package webui

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/kbuechl/audible-hardcover-sync/internal/audible"
	"github.com/kbuechl/audible-hardcover-sync/internal/hardcover"
	"github.com/kbuechl/audible-hardcover-sync/internal/state"
)

// fakeDater holds reads' dates on Hardcover.
type fakeDater struct {
	reads        map[int64]hardcover.ReadDates
	failOn       int64
	landThenFail int64
	calls        []string
	// failReads makes ReadDatesFor fail; failReadsAfterWrite turns it on
	// after the next write.
	failReads, failReadsAfterWrite bool
}

func (f *fakeDater) ReadDatesFor(_ context.Context, ids []int64) (map[int64]hardcover.ReadDates, error) {
	if f.failReads {
		return nil, errors.New("hardcover timed out")
	}
	out := map[int64]hardcover.ReadDates{}
	for _, id := range ids {
		if r, ok := f.reads[id]; ok {
			out[id] = r
		}
	}
	return out, nil
}

func (f *fakeDater) SetReadDateStrings(_ context.Context, id int64, started, finished string) error {
	f.calls = append(f.calls, fmt.Sprintf("read %d %q %q", id, started, finished))
	if f.failReadsAfterWrite {
		f.failReads = true
	}
	if f.failOn == id {
		return errors.New("hardcover down")
	}
	r := f.reads[id]
	r.StartedAt, r.FinishedAt = started, finished
	f.reads[id] = r
	if f.landThenFail == id {
		return errors.New("timeout")
	}
	return nil
}

// syncedAt is when the app added the books: the day Hardcover put on their
// reads.
var syncedAt = time.Date(2026, 12, 30, 20, 0, 0, 0, time.UTC)

func newDatesServer(t *testing.T) (*Server, *state.Store, *fakeDater, *[]audible.LibraryItem) {
	t.Helper()
	store := newTestStore(t)
	add := func(asin string, bookID, userBookID int64, reads ...int64) {
		store.Upsert(state.BookState{ASIN: asin, Title: "Book " + asin, Author: "A", Status: state.StatusFinished, HardcoverBookID: &bookID})
		store.RecordAction(state.SyncAction{ASIN: asin, Kind: state.ActionInserted, UserBookID: userBookID, CreatedReadIDs: reads, At: syncedAt})
	}
	// A1: the app added it; its read 901 carries the sync day; the user
	// added read 902 themselves. A2: added by the app, unfinished on
	// Audible. A3: added by the app, finished on Audible with no date.
	add("A1", 1, 101, 901)
	add("A2", 2, 102, 911)
	add("A3", 3, 103, 921)
	f := &fakeDater{reads: map[int64]hardcover.ReadDates{
		901: {ID: 901, UserBookID: 101, StartedAt: "2026-12-30", FinishedAt: "2026-12-30"},
		902: {ID: 902, UserBookID: 101, StartedAt: "2026-12-30", FinishedAt: "2026-12-30"},
		911: {ID: 911, UserBookID: 102, StartedAt: "2026-12-30"},
		921: {ID: 921, UserBookID: 103, StartedAt: "2026-12-30", FinishedAt: "2026-12-30"},
	}}
	finished := time.Date(2025, 3, 9, 18, 0, 0, 0, time.UTC)
	lib := []audible.LibraryItem{
		{ASIN: "A1", IsFinished: true, FinishedAt: &finished},
		{ASIN: "A2", PercentComplete: 40},
		{ASIN: "A3", IsFinished: true},
	}
	srv := New(store, nil)
	srv.testDater = f
	srv.testAudibleLibrary = func(context.Context) ([]audible.LibraryItem, error) { return lib, nil }
	return srv, store, f, &lib
}

func drainDates(srv *Server) {
	for srv.runNextReadDateFix(context.Background()) {
	}
}

func TestProposeDates(t *testing.T) {
	days := []string{"2026-12-30", "2026-12-31"}
	for _, tc := range []struct {
		name                      string
		cur                       hardcover.ReadDates
		audible                   string
		wantStarted, wantFinished string
		wantChanges               string
		wantConflict              bool
	}{
		{"sync day becomes Audible's date, start cleared", hardcover.ReadDates{StartedAt: "2026-12-30", FinishedAt: "2026-12-30"}, "2025-03-09", "", "2025-03-09", "[correct_finish remove_start]", false},
		{"sync day (UTC) also counts", hardcover.ReadDates{FinishedAt: "2026-12-31"}, "2025-03-09", "", "2025-03-09", "[correct_finish]", false},
		{"no Audible date clears the sync day", hardcover.ReadDates{StartedAt: "2026-12-30", FinishedAt: "2026-12-30"}, "", "", "", "[remove_finish remove_start]", false},
		{"no finish date gets Audible's", hardcover.ReadDates{}, "2025-03-09", "", "2025-03-09", "[add_finish]", false},
		{"a finish date the user set stays", hardcover.ReadDates{FinishedAt: "2025-02-01"}, "2025-03-09", "", "2025-02-01", "[]", false},
		{"a start date the user set stays", hardcover.ReadDates{StartedAt: "2025-01-20", FinishedAt: "2026-12-30"}, "2025-03-09", "2025-01-20", "2025-03-09", "[correct_finish]", false},
		{"already right", hardcover.ReadDates{FinishedAt: "2025-03-09"}, "2025-03-09", "", "2025-03-09", "[]", false},
		// Finished on the day it synced: the finish is right, but the
		// start is still the sync's doing.
		{"a sync-day start goes even on the finish day", hardcover.ReadDates{StartedAt: "2026-12-30", FinishedAt: "2026-12-30"}, "2026-12-30", "", "2026-12-30", "[remove_start]", false},
		{"the user's start after Audible's finish is a conflict", hardcover.ReadDates{StartedAt: "2025-06-01", FinishedAt: "2026-12-30"}, "2025-03-09", "2025-06-01", "2025-03-09", "[correct_finish]", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, changes, conflict := proposeDates(tc.cur, days, tc.audible)
			if s != tc.wantStarted || f != tc.wantFinished || fmt.Sprint(changes) != tc.wantChanges || conflict != tc.wantConflict {
				t.Errorf("= %q %q %v %v, want %q %q %v %v", s, f, changes, conflict, tc.wantStarted, tc.wantFinished, tc.wantChanges, tc.wantConflict)
			}
		})
	}
}

func TestReadDates_PreviewListsOnlyTheAppsReadsOnFinishedBooks(t *testing.T) {
	srv, _, _, _ := newDatesServer(t)
	p := decodeJSON[readDatePreview](t, getJSON(t, srv, "/api/read-date-fixes/preview"))
	if len(p.Reads) != 2 || p.BatchLimit != maxReadDateBatch {
		t.Fatalf("preview = %+v, want reads 901 and 921", p)
	}
	a1, a3 := p.Reads[0], p.Reads[1]
	if a1.ReadID != 901 || a1.Started != "2026-12-30" || a1.NewStarted != "" || a1.NewFinished != "2025-03-09" {
		t.Errorf("A1 = %+v, want 901 moved to Audible's date, start cleared", a1)
	}
	if a3.ReadID != 921 || a3.NewFinished != "" || a3.NewStarted != "" {
		t.Errorf("A3 = %+v, want the sync day cleared", a3)
	}
}

const queue901 = `{"reads":[{"readId":901,"started":"2026-12-30","finished":"2026-12-30","newStarted":"","newFinished":"2025-03-09"}]}`

func TestReadDates_MovesExactlyWhatWasConfirmedAndPutsBack(t *testing.T) {
	srv, store, f, _ := newDatesServer(t)
	rec := postJSON(t, srv, "/api/read-date-fixes", `{"reads":[
		{"readId":901,"started":"2026-12-30","finished":"2026-12-30","newStarted":"","newFinished":"2025-03-09"},
		{"readId":921,"started":"2026-12-30","finished":"2026-12-30","newStarted":"","newFinished":"2026-01-01"},
		{"readId":902,"started":"2026-12-30","finished":"2026-12-30","newStarted":"","newFinished":""}]}`)
	got := decodeJSON[editionFixResponse](t, rec)
	if got.Added != 1 || got.Skipped != 2 {
		t.Fatalf("queue = %+v, want 901 added; 921 (different proposal) and 902 (the user's read) skipped", got)
	}
	if len(f.calls) != 0 {
		t.Fatalf("written before the worker ran: %v", f.calls)
	}
	drainDates(srv)
	if r := f.reads[901]; r.StartedAt != "" || r.FinishedAt != "2025-03-09" || f.reads[902].FinishedAt != "2026-12-30" {
		t.Fatalf("reads = %+v, want 901 on Audible's date and 902 untouched", f.reads)
	}
	if fx, _ := store.ReadDateFixFor(901); fx.Status != state.DatesDone || fx.PrevFinished != "2026-12-30" {
		t.Errorf("fix = %+v, want done with the old dates kept", fx)
	}
	if rec := postJSON(t, srv, "/api/read-date-fixes/901/put-back", ``); rec.Code != http.StatusNoContent {
		t.Fatalf("put back = %d %s", rec.Code, rec.Body)
	}
	if r := f.reads[901]; r.StartedAt != "2026-12-30" || r.FinishedAt != "2026-12-30" {
		t.Errorf("after put back = %+v", r)
	}
	if rec := postJSON(t, srv, "/api/read-date-fixes/901/put-back", ``); rec.Code != http.StatusConflict {
		t.Errorf("second put back = %d, want 409", rec.Code)
	}
}

func TestReadDates_LeavesDatesTheUserChanged(t *testing.T) {
	srv, store, f, _ := newDatesServer(t)
	postJSON(t, srv, "/api/read-date-fixes", queue901)
	r := f.reads[901]
	r.FinishedAt = "2025-02-14" // the user fixed it by hand first
	f.reads[901] = r
	drainDates(srv)
	if fx, _ := store.ReadDateFixFor(901); fx.Status != state.DatesSkipped || len(f.calls) != 0 {
		t.Errorf("fix = %+v calls %v, want skipped with nothing written", fx, f.calls)
	}
}

func TestReadDates_PutBackLeavesDatesTheUserChangedSince(t *testing.T) {
	srv, _, f, _ := newDatesServer(t)
	postJSON(t, srv, "/api/read-date-fixes", queue901)
	drainDates(srv)
	r := f.reads[901]
	r.StartedAt = "2025-02-01"
	f.reads[901] = r
	f.calls = nil
	if rec := postJSON(t, srv, "/api/read-date-fixes/901/put-back", ``); rec.Code != http.StatusConflict || len(f.calls) != 0 {
		t.Errorf("put back = %d calls %v, want 409 and nothing written", rec.Code, f.calls)
	}
}

// An error from Hardcover doesn't prove the write didn't land; a restart
// part way runs the fix again, and a read already on its new dates counts
// as done without a second write.
func TestReadDates_WritesThatLandedAndRestarts(t *testing.T) {
	srv, store, f, _ := newDatesServer(t)
	f.landThenFail = 901
	postJSON(t, srv, "/api/read-date-fixes", queue901)
	drainDates(srv)
	if fx, _ := store.ReadDateFixFor(901); fx.Status != state.DatesDone {
		t.Errorf("landed despite an error: fix = %+v, want done", fx)
	}

	srv, store, f, _ = newDatesServer(t)
	postJSON(t, srv, "/api/read-date-fixes", queue901)
	store.NextReadDateFix()
	store.MarkReadDateWriteAttempted(901)
	f.reads[901] = hardcover.ReadDates{ID: 901, UserBookID: 101, FinishedAt: "2025-03-09"} // written, then the app stopped
	if n, _ := store.RequeueRunningReadDateFixes(); n != 1 {
		t.Fatalf("requeued %d", n)
	}
	drainDates(srv)
	if fx, _ := store.ReadDateFixFor(901); fx.Status != state.DatesDone || len(f.calls) != 0 {
		t.Errorf("after restart: fix = %+v calls %v, want done with no second write", fx, f.calls)
	}
}

func TestReadDates_FailedWriteIsReported(t *testing.T) {
	srv, store, f, _ := newDatesServer(t)
	f.failOn = 901
	postJSON(t, srv, "/api/read-date-fixes", queue901)
	drainDates(srv)
	fx, _ := store.ReadDateFixFor(901)
	if fx.Status != state.DatesFailed || f.reads[901].FinishedAt != "2026-12-30" {
		t.Errorf("fix = %+v, want failed and the read unchanged", fx)
	}
	postJSON(t, srv, "/api/read-date-fixes/clear", ``)
	if l := decodeJSON[readDateFixesDTO](t, getJSON(t, srv, "/api/read-date-fixes")); len(l.Items) != 0 {
		t.Errorf("Clear finished kept %+v", l.Items)
	}
}

func TestReadDates_NotWantedIsLeftAlone(t *testing.T) {
	srv, store, f, _ := newDatesServer(t)
	postJSON(t, srv, "/api/read-date-fixes", queue901)
	store.SeeReviewBook(state.ReviewBook{ASIN: "A1"})
	store.SetDecision([]string{"A1"}, state.DecisionNotWanted)
	drainDates(srv)
	if fx, _ := store.ReadDateFixFor(901); fx.Status != state.DatesSkipped || len(f.calls) != 0 {
		t.Errorf("fix = %+v calls %v, want skipped", fx, f.calls)
	}
	if p := decodeJSON[readDatePreview](t, getJSON(t, srv, "/api/read-date-fixes/preview")); len(p.Reads) != 1 || p.Reads[0].ReadID != 921 {
		t.Errorf("preview = %+v, want A1 left out", p)
	}
}

func TestReadDates_CancelAndCrossSite(t *testing.T) {
	srv, _, f, _ := newDatesServer(t)
	postJSON(t, srv, "/api/read-date-fixes", queue901)
	if got := decodeJSON[map[string]int](t, postJSON(t, srv, "/api/read-date-fixes/cancel", ``)); got["cancelled"] != 1 {
		t.Errorf("cancel = %v", got)
	}
	drainDates(srv)
	if len(f.calls) != 0 {
		t.Errorf("calls after cancel = %v", f.calls)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/read-date-fixes", nil)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("cross-site = %d, want 403", rec.Code)
	}
}

// The user set the very dates the fix would have, before it ran: the fix
// didn't change anything, so there is nothing for Put back to undo.
func TestReadDates_UsersOwnMatchingEditIsNotOwned(t *testing.T) {
	srv, store, f, _ := newDatesServer(t)
	postJSON(t, srv, "/api/read-date-fixes", queue901)
	f.reads[901] = hardcover.ReadDates{ID: 901, UserBookID: 101, FinishedAt: "2025-03-09"}
	drainDates(srv)
	fx, _ := store.ReadDateFixFor(901)
	if fx.Status != state.DatesSkipped || fx.Message != msgAlreadySet || len(f.calls) != 0 {
		t.Fatalf("fix = %+v calls %v, want skipped as already set", fx, f.calls)
	}
	if rec := postJSON(t, srv, "/api/read-date-fixes/901/put-back", ``); rec.Code != http.StatusConflict || len(f.calls) != 0 {
		t.Errorf("put back = %d calls %v, want 409 and nothing written", rec.Code, f.calls)
	}
}

func TestReadDates_UnsureFinishDatesGoToReview(t *testing.T) {
	later := time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		setup  func(store *state.Store, lib []audible.LibraryItem)
		reason string
	}{
		{"re-listen tracked by the app", func(store *state.Store, _ []audible.LibraryItem) {
			store.RecordAction(state.SyncAction{ASIN: "A1", Kind: state.ActionReadStarted, UserBookID: 101, At: syncedAt.Add(time.Hour)})
		}, reviewRelisten},
		{"Audible finish after the sync", func(_ *state.Store, lib []audible.LibraryItem) {
			lib[0].FinishedAt = &later
		}, reviewLater},
		{"listening again on Audible", func(_ *state.Store, lib []audible.LibraryItem) {
			lib[0].IsFinished, lib[0].PercentComplete, lib[0].RuntimeSeconds = false, 10, 36000
		}, reviewListening},
		{"the user's start after Audible's finish", func(store *state.Store, _ []audible.LibraryItem) {}, reviewConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, store, f, lib := newDatesServer(t)
			if tc.reason == reviewConflict {
				f.reads[901] = hardcover.ReadDates{ID: 901, UserBookID: 101, StartedAt: "2025-06-01", FinishedAt: "2026-12-30"}
			}
			tc.setup(store, *lib)
			p := decodeJSON[readDatePreview](t, getJSON(t, srv, "/api/read-date-fixes/preview"))
			for _, r := range p.Reads {
				if r.ReadID == 901 {
					t.Fatalf("901 offered as a fix: %+v", r)
				}
			}
			if len(p.Review) != 1 || p.Review[0].ReadID != 901 || p.Review[0].Reason != tc.reason {
				t.Fatalf("review = %+v, want 901: %s", p.Review, tc.reason)
			}
			if got := decodeJSON[editionFixResponse](t, postJSON(t, srv, "/api/read-date-fixes", queue901)); got.Added != 0 {
				t.Errorf("queued a read under review: %+v", got)
			}
		})
	}
}

// Audible's timestamp and the sync day are both read in the server's zone,
// the one every date write uses.
func TestReadDates_DatesUseTheServersTimeZone(t *testing.T) {
	la, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Skip("no zone data")
	}
	old := hardcover.DateZone
	hardcover.DateZone = la
	t.Cleanup(func() { hardcover.DateZone = old })
	srv, store, f, lib := newDatesServer(t)
	// Synced at 6 PM on Dec 30 in LA (Dec 31 in UTC); Hardcover put the
	// UTC day on read 931. Finished at 8 PM on Mar 9 in LA (Mar 10 UTC).
	evening := time.Date(2026, 12, 31, 2, 0, 0, 0, time.UTC)
	bookID := int64(4)
	store.Upsert(state.BookState{ASIN: "A4", Title: "Book A4", Author: "A", Status: state.StatusFinished, HardcoverBookID: &bookID})
	store.RecordAction(state.SyncAction{ASIN: "A4", Kind: state.ActionInserted, UserBookID: 104, CreatedReadIDs: []int64{931}, At: evening})
	f.reads[931] = hardcover.ReadDates{ID: 931, UserBookID: 104, FinishedAt: "2026-12-31"}
	fin := time.Date(2025, 3, 10, 4, 0, 0, 0, time.UTC)
	*lib = append(*lib, audible.LibraryItem{ASIN: "A4", IsFinished: true, FinishedAt: &fin})
	p := decodeJSON[readDatePreview](t, getJSON(t, srv, "/api/read-date-fixes/preview"))
	for _, r := range p.Reads {
		if r.ReadID == 931 {
			if r.NewFinished != "2025-03-09" {
				t.Errorf("931 → %q, want the LA date 2025-03-09", r.NewFinished)
			}
			return
		}
	}
	t.Errorf("931 not offered: %+v", p)
}

// A write Hardcover can't confirm stays unverified with its earlier dates:
// Clear finished keeps it, the worker checks again later, and Put back
// still works.
func TestReadDates_UnconfirmedWriteStaysUnverified(t *testing.T) {
	srv, store, f, _ := newDatesServer(t)
	f.failOn, f.failReadsAfterWrite = 901, true
	postJSON(t, srv, "/api/read-date-fixes", queue901)
	drainDates(srv)
	fx, _ := store.ReadDateFixFor(901)
	if fx.Status != state.DatesUnverified || fx.PrevFinished != "2026-12-30" {
		t.Fatalf("fix = %+v, want unverified with the old dates kept", fx)
	}
	postJSON(t, srv, "/api/read-date-fixes/clear", ``)
	postJSON(t, srv, "/api/read-date-fixes/cancel", ``)
	if l := decodeJSON[readDateFixesDTO](t, getJSON(t, srv, "/api/read-date-fixes")); l.Unverified != 1 {
		t.Fatalf("after clear and cancel: %+v, want the unverified fix kept", l)
	}

	// Hardcover answers again, and the write had landed after all.
	f.failReads, f.failReadsAfterWrite, f.failOn = false, false, 0
	f.reads[901] = hardcover.ReadDates{ID: 901, UserBookID: 101, FinishedAt: "2025-03-09"}
	old := state.ReadDateRecheckAfter
	state.ReadDateRecheckAfter = 0
	t.Cleanup(func() { state.ReadDateRecheckAfter = old })
	srv.runNextReadDateFix(context.Background())
	if fx, _ := store.ReadDateFixFor(901); fx.Status != state.DatesDone {
		t.Fatalf("after recheck: %+v, want done", fx)
	}
	if rec := postJSON(t, srv, "/api/read-date-fixes/901/put-back", ``); rec.Code != http.StatusNoContent || f.reads[901].FinishedAt != "2026-12-30" {
		t.Errorf("put back = %d, read %+v", rec.Code, f.reads[901])
	}
}

func TestReadDates_PutBackWithNoAnswerCanBePressedAgain(t *testing.T) {
	srv, store, f, _ := newDatesServer(t)
	postJSON(t, srv, "/api/read-date-fixes", queue901)
	drainDates(srv)
	f.failOn, f.failReadsAfterWrite = 901, true
	if rec := postJSON(t, srv, "/api/read-date-fixes/901/put-back", ``); rec.Code != http.StatusBadGateway {
		t.Fatalf("put back = %d, want 502", rec.Code)
	}
	if fx, _ := store.ReadDateFixFor(901); fx.Status != state.DatesDone || fx.Message != msgPutBackLost {
		t.Fatalf("fix = %+v, want still done, asking to press again", fx)
	}
	f.failReads, f.failReadsAfterWrite, f.failOn = false, false, 0
	if rec := postJSON(t, srv, "/api/read-date-fixes/901/put-back", ``); rec.Code != http.StatusNoContent {
		t.Errorf("second put back = %d %s", rec.Code, rec.Body)
	}
}

// Queueing again never replaces a fix that changed a read, so its earlier
// dates stay for Put back.
func TestReadDates_QueueingAgainKeepsUndoHistory(t *testing.T) {
	srv, store, f, _ := newDatesServer(t)
	postJSON(t, srv, "/api/read-date-fixes", queue901)
	drainDates(srv)
	// Hardcover moves the read back to the sync day by itself; the
	// preview leaves it out until it is put back.
	f.reads[901] = hardcover.ReadDates{ID: 901, UserBookID: 101, StartedAt: "2026-12-30", FinishedAt: "2026-12-30"}
	if got := decodeJSON[editionFixResponse](t, postJSON(t, srv, "/api/read-date-fixes", queue901)); got.Added != 0 {
		t.Errorf("queued again: %+v", got)
	}
	n, err := store.QueueReadDateFixes([]state.ReadDateFix{{ReadID: 901, ASIN: "A1", PrevStarted: "x", PrevFinished: "y"}})
	if err != nil || n != 0 {
		t.Errorf("store queue over a done fix = %d %v, want 0", n, err)
	}
	if fx, _ := store.ReadDateFixFor(901); fx.Status != state.DatesDone || fx.PrevFinished != "2026-12-30" {
		t.Errorf("fix = %+v, want done with its earlier dates", fx)
	}
}

func TestReadDates_ReadMovedToAnotherBookIsLeft(t *testing.T) {
	srv, store, f, _ := newDatesServer(t)
	postJSON(t, srv, "/api/read-date-fixes", queue901)
	r := f.reads[901]
	r.UserBookID = 999
	f.reads[901] = r
	drainDates(srv)
	if fx, _ := store.ReadDateFixFor(901); fx.Status != state.DatesSkipped || fx.Message != msgMoved || len(f.calls) != 0 {
		t.Errorf("fix = %+v calls %v, want skipped as moved", fx, f.calls)
	}
}

func TestReadDates_ListCountsDatesASyncWillRetry(t *testing.T) {
	srv, store, _, _ := newDatesServer(t)
	store.AddPendingReadDates(state.PendingReadDates{ASIN: "A1", ReadID: 901, Finished: "2025-03-09"})
	if l := decodeJSON[readDateFixesDTO](t, getJSON(t, srv, "/api/read-date-fixes")); l.PendingSync != 1 {
		t.Errorf("pendingSync = %d, want 1", l.PendingSync)
	}
}
