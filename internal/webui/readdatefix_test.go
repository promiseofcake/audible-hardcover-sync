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
}

func (f *fakeDater) ReadDatesFor(_ context.Context, ids []int64) (map[int64]hardcover.ReadDates, error) {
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
		wantChanged               bool
	}{
		{"sync day becomes Audible's date, start cleared", hardcover.ReadDates{StartedAt: "2026-12-30", FinishedAt: "2026-12-30"}, "2025-03-09", "", "2025-03-09", true},
		{"sync day (UTC) also counts", hardcover.ReadDates{FinishedAt: "2026-12-31"}, "2025-03-09", "", "2025-03-09", true},
		{"no Audible date clears the sync day", hardcover.ReadDates{StartedAt: "2026-12-30", FinishedAt: "2026-12-30"}, "", "", "", true},
		{"no finish date gets Audible's", hardcover.ReadDates{}, "2025-03-09", "", "2025-03-09", true},
		{"a finish date the user set stays", hardcover.ReadDates{FinishedAt: "2025-02-01"}, "2025-03-09", "", "2025-02-01", false},
		{"a start date the user set stays", hardcover.ReadDates{StartedAt: "2025-01-20", FinishedAt: "2026-12-30"}, "2025-03-09", "2025-01-20", "2025-03-09", true},
		{"already right", hardcover.ReadDates{FinishedAt: "2025-03-09"}, "2025-03-09", "", "2025-03-09", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, changed := proposeDates(tc.cur, days, tc.audible)
			if s != tc.wantStarted || f != tc.wantFinished || changed != tc.wantChanged {
				t.Errorf("= %q %q %v, want %q %q %v", s, f, changed, tc.wantStarted, tc.wantFinished, tc.wantChanged)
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
