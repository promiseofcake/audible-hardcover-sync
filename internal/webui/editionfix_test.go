package webui

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/kbuechl/audible-hardcover-sync/internal/hardcover"
	"github.com/kbuechl/audible-hardcover-sync/internal/state"
)

// fakeFixer is a Hardcover library for Fix editions: entries by book id,
// each with its edition and reads.
type fakeFixer struct {
	books  map[int64]hardcover.UserBook // by book id
	reads  map[int64][]hardcover.ReadEdition
	failOn string
	// landThenFail makes the named call change Hardcover and still
	// return an error, as a timeout after the write landed would.
	landThenFail string
	calls        []string
}

func (f *fakeFixer) FetchUserBooks(context.Context) (map[int64]hardcover.UserBook, error) {
	out := map[int64]hardcover.UserBook{}
	for k, v := range f.books {
		out[k] = v
	}
	return out, nil
}

func (f *fakeFixer) entry(id int64) (int64, bool) {
	for bookID, ub := range f.books {
		if ub.ID == id {
			return bookID, true
		}
	}
	return 0, false
}

func (f *fakeFixer) EntryEditions(_ context.Context, id int64) (*int64, []hardcover.ReadEdition, bool, error) {
	bookID, ok := f.entry(id)
	if !ok {
		return nil, nil, false, nil
	}
	return f.books[bookID].EditionID, f.reads[id], true, nil
}

func (f *fakeFixer) SetEntryEdition(_ context.Context, id, edition int64) error {
	call := fmt.Sprintf("entry %d edition %d", id, edition)
	f.calls = append(f.calls, call)
	if f.failOn == call {
		return errors.New("hardcover down")
	}
	bookID, _ := f.entry(id)
	ub := f.books[bookID]
	ub.EditionID = &edition
	f.books[bookID] = ub
	if f.landThenFail == call {
		return errors.New("timeout")
	}
	return nil
}

func (f *fakeFixer) SetReadEdition(_ context.Context, id, edition int64) error {
	call := fmt.Sprintf("read %d edition %d", id, edition)
	f.calls = append(f.calls, call)
	if f.failOn == call {
		return errors.New("hardcover down")
	}
	for entry, rs := range f.reads {
		for i := range rs {
			if rs[i].ID == id {
				f.reads[entry][i].EditionID = &edition
			}
		}
	}
	return nil
}

func i64(n int64) *int64 { return &n }

// seedFixBook adds a synced book on bookID whose linked audiobook edition
// is bookID*10; created logs that the app added it.
func seedFixBook(t *testing.T, store *state.Store, asin string, bookID int64, created bool) {
	t.Helper()
	store.Upsert(state.BookState{ASIN: asin, Title: "Book " + asin, Author: "A", Status: state.StatusFinished, HardcoverBookID: &bookID})
	store.SetEdition(state.EditionRecord{ASIN: asin, BookID: bookID, EditionID: i64(bookID * 10), Audiobook: true, ASINLinked: true})
	if created {
		store.RecordAction(state.SyncAction{ASIN: asin, Kind: state.ActionInserted, UserBookID: bookID + 100})
	}
}

func getJSON(t *testing.T, srv *Server, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

func drainFixes(srv *Server) {
	for srv.runNextEditionFix(context.Background()) {
	}
}

func newFixServer(t *testing.T) (*Server, *state.Store, *fakeFixer) {
	store := newTestStore(t)
	// Frozen 2 (book 1): added by the app, on the print edition 7 with one
	// read there. Book 2: the user's own entry, on print edition 8. Book 3:
	// already on its audiobook edition 30.
	seedFixBook(t, store, "A1", 1, true)
	seedFixBook(t, store, "A2", 2, false)
	seedFixBook(t, store, "A3", 3, true)
	f := &fakeFixer{
		books: map[int64]hardcover.UserBook{
			1: {ID: 101, BookID: 1, EditionID: i64(7)},
			2: {ID: 102, BookID: 2, EditionID: i64(8)},
			3: {ID: 103, BookID: 3, EditionID: i64(30), Audiobook: true},
		},
		reads: map[int64][]hardcover.ReadEdition{
			101: {{ID: 901, EditionID: i64(7)}, {ID: 902, EditionID: i64(5)}},
		},
	}
	srv := New(store, nil)
	srv.testFixer = f
	return srv, store, f
}

func TestEditionFix_PreviewListsAppEntriesByDefault(t *testing.T) {
	srv, _, _ := newFixServer(t)
	p := decodeJSON[editionFixPreview](t, getJSON(t, srv, "/api/edition-fixes/preview"))
	if len(p.Books) != 1 || p.Books[0].ASIN != "A1" || *p.Books[0].FromEditionID != 7 || p.Books[0].ToEditionID != 10 || p.OwnHidden != 1 {
		t.Fatalf("preview = %+v, want only A1 7→10 and one own entry hidden", p)
	}
	p = decodeJSON[editionFixPreview](t, getJSON(t, srv, "/api/edition-fixes/preview?own=1"))
	if len(p.Books) != 2 || p.Books[1].ASIN != "A2" || p.Books[1].Created {
		t.Fatalf("preview with own = %+v, want A1 and A2", p)
	}
}

func TestEditionFix_MovesOnlyWhatWasConfirmed(t *testing.T) {
	srv, store, f := newFixServer(t)
	rec := postJSON(t, srv, "/api/edition-fixes", `{"books":[
		{"asin":"A1","userBookId":101,"fromEditionId":7,"toEditionId":10},
		{"asin":"A2","userBookId":102,"fromEditionId":99,"toEditionId":20},
		{"asin":"A3","userBookId":103,"fromEditionId":30,"toEditionId":30}]}`)
	got := decodeJSON[editionFixResponse](t, rec)
	if rec.Code != http.StatusOK || got.Added != 1 || got.Skipped != 2 {
		t.Fatalf("queue = %d %+v, want A1 added; A2 (edition differs from the preview) and A3 skipped", rec.Code, got)
	}
	if len(f.calls) != 0 {
		t.Fatalf("calls before the worker ran = %v", f.calls)
	}
	drainFixes(srv)
	// The entry and its read on the old edition move; the read on edition
	// 5 the user picked stays.
	want := []string{"entry 101 edition 10", "read 901 edition 10"}
	if fmt.Sprint(f.calls) != fmt.Sprint(want) {
		t.Errorf("calls = %v, want %v", f.calls, want)
	}
	fx, _ := store.EditionFixFor("A1")
	if fx.Status != state.FixDone || len(fx.MovedReadIDs) != 1 {
		t.Errorf("fix = %+v, want done with one read moved", fx)
	}
	acts, _ := store.Actions("A1")
	if len(acts) != 2 || acts[1].Kind != state.ActionEditionFixed || acts[1].PrevEditionID != 7 || acts[1].SetEditionID != 10 {
		t.Errorf("actions = %+v, want the move logged", acts)
	}
	// Now on the audiobook edition: it leaves the preview.
	if p := decodeJSON[editionFixPreview](t, getJSON(t, srv, "/api/edition-fixes/preview?own=1")); len(p.Books) != 1 || p.Books[0].ASIN != "A2" {
		t.Errorf("preview after = %+v, want only A2", p)
	}
}

func TestEditionFix_LeavesAnEntryTheUserChanged(t *testing.T) {
	srv, store, f := newFixServer(t)
	postJSON(t, srv, "/api/edition-fixes", `{"books":[{"asin":"A1","userBookId":101,"fromEditionId":7,"toEditionId":10}]}`)
	// The user picks another edition on Hardcover before the worker runs.
	ub := f.books[1]
	ub.EditionID = i64(6)
	f.books[1] = ub
	drainFixes(srv)
	if fx, _ := store.EditionFixFor("A1"); fx.Status != state.FixSkipped || len(f.calls) != 0 {
		t.Errorf("fix = %+v calls %v, want skipped with nothing changed", fx, f.calls)
	}
}

func TestEditionFix_NotWantedIsLeftAlone(t *testing.T) {
	srv, store, f := newFixServer(t)
	postJSON(t, srv, "/api/edition-fixes", `{"books":[{"asin":"A1","userBookId":101,"fromEditionId":7,"toEditionId":10}]}`)
	store.SeeReviewBook(state.ReviewBook{ASIN: "A1"})
	store.SetDecision([]string{"A1"}, state.DecisionNotWanted)
	drainFixes(srv)
	if fx, _ := store.EditionFixFor("A1"); fx.Status != state.FixSkipped || len(f.calls) != 0 {
		t.Errorf("fix = %+v calls %v, want skipped", fx, f.calls)
	}
}

func TestEditionFix_PutBack(t *testing.T) {
	srv, store, f := newFixServer(t)
	postJSON(t, srv, "/api/edition-fixes", `{"books":[{"asin":"A1","userBookId":101,"fromEditionId":7,"toEditionId":10}]}`)
	drainFixes(srv)
	f.calls = nil
	rec := postJSON(t, srv, "/api/edition-fixes/A1/put-back", ``)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("put back = %d %s", rec.Code, rec.Body)
	}
	want := []string{"read 901 edition 7", "entry 101 edition 7"}
	if fmt.Sprint(f.calls) != fmt.Sprint(want) {
		t.Errorf("calls = %v, want %v", f.calls, want)
	}
	if fx, _ := store.EditionFixFor("A1"); fx.Status != state.FixRestored {
		t.Errorf("fix = %+v, want restored", fx)
	}
	if acts, _ := store.Actions("A1"); len(acts) != 1 {
		t.Errorf("actions = %+v, want only the insert left", acts)
	}
	if rec := postJSON(t, srv, "/api/edition-fixes/A1/put-back", ``); rec.Code != http.StatusConflict {
		t.Errorf("second put back = %d, want 409", rec.Code)
	}
}

func TestEditionFix_PutBackLeavesAnEditionTheUserPicked(t *testing.T) {
	srv, _, f := newFixServer(t)
	postJSON(t, srv, "/api/edition-fixes", `{"books":[{"asin":"A1","userBookId":101,"fromEditionId":7,"toEditionId":10}]}`)
	drainFixes(srv)
	ub := f.books[1]
	ub.EditionID = i64(6)
	f.books[1] = ub
	f.calls = nil
	if rec := postJSON(t, srv, "/api/edition-fixes/A1/put-back", ``); rec.Code != http.StatusConflict || len(f.calls) != 0 {
		t.Errorf("put back = %d calls %v, want 409 and nothing changed", rec.Code, f.calls)
	}
}

func TestEditionFix_ResumesAfterRestartAndCancels(t *testing.T) {
	srv, store, _ := newFixServer(t)
	postJSON(t, srv, "/api/edition-fixes", `{"includeOwn":true,"books":[
		{"asin":"A1","userBookId":101,"fromEditionId":7,"toEditionId":10},
		{"asin":"A2","userBookId":102,"fromEditionId":8,"toEditionId":20}]}`)
	store.NextEditionFix() // A1 was running when the app stopped, before any write
	if n, _ := store.RequeueRunningEditionFixes(); n != 1 {
		t.Fatalf("requeued = %d", n)
	}
	rec := postJSON(t, srv, "/api/edition-fixes/cancel", ``)
	if got := decodeJSON[map[string]int](t, rec); got["cancelled"] != 2 {
		t.Errorf("cancel = %v, want 2", got)
	}
	list := decodeJSON[editionFixesDTO](t, getJSON(t, srv, "/api/edition-fixes"))
	if len(list.Items) != 0 {
		t.Errorf("list = %+v, want empty", list)
	}
}

func TestEditionFix_RefusesCrossSite(t *testing.T) {
	srv, _, _ := newFixServer(t)
	req := httptest.NewRequest(http.MethodPost, "/api/edition-fixes", nil)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("cross-site = %d, want 403", rec.Code)
	}
}

func (f *fakeFixer) setEntry(bookID, edition int64) {
	ub := f.books[bookID]
	ub.EditionID = &edition
	f.books[bookID] = ub
}

func (f *fakeFixer) setRead(entry, read, edition int64) {
	for i, r := range f.reads[entry] {
		if r.ID == read {
			f.reads[entry][i].EditionID = &edition
		}
	}
}

func (f *fakeFixer) readOn(entry, read int64) int64 {
	for _, r := range f.reads[entry] {
		if r.ID == read {
			return *r.EditionID
		}
	}
	return 0
}

const queueA1 = `{"books":[{"asin":"A1","userBookId":101,"fromEditionId":7,"toEditionId":10}]}`

func fixActions(t *testing.T, store *state.Store, asin string) []state.SyncAction {
	t.Helper()
	acts, err := store.Actions(asin)
	if err != nil {
		t.Fatal(err)
	}
	var out []state.SyncAction
	for _, a := range acts {
		if a.Kind == state.ActionEditionFixed {
			out = append(out, a)
		}
	}
	return out
}

// Review P1 #3, scenario A: the user picks the audiobook edition on
// Hardcover before the move runs. Nothing is written, and the app doesn't
// offer to put back a change it didn't make.
func TestEditionFix_TargetPickedByTheUserIsNotClaimed(t *testing.T) {
	srv, store, f := newFixServer(t)
	postJSON(t, srv, "/api/edition-fixes", queueA1)
	f.setEntry(1, 10)
	drainFixes(srv)
	fx, _ := store.EditionFixFor("A1")
	if fx.Status != state.FixSkipped || len(f.calls) != 0 || len(fixActions(t, store, "A1")) != 0 {
		t.Fatalf("fix = %+v calls %v, want skipped, no writes, nothing logged", fx, f.calls)
	}
	if rec := postJSON(t, srv, "/api/edition-fixes/A1/put-back", ``); rec.Code != http.StatusConflict || f.readOn(101, 901) != 7 {
		t.Errorf("put back = %d, want 409 and the user's edition kept", rec.Code)
	}
}

// startMove leaves A1 as a restart would find it: marked moving, with its
// planned reads, and requeued.
func startMove(t *testing.T, srv *Server, store *state.Store, plan ...int64) {
	t.Helper()
	postJSON(t, srv, "/api/edition-fixes", queueA1)
	if f, _ := store.NextEditionFix(); f == nil {
		t.Fatal("nothing queued")
	}
	if err := store.StartEditionFixMove("A1", plan); err != nil {
		t.Fatal(err)
	}
	if n, _ := store.RequeueRunningEditionFixes(); n != 1 {
		t.Fatalf("requeued %d", n)
	}
}

// Review P1 #3, scenario B and the restart points it lists: a move that
// stopped part way is finished from what Hardcover shows, without
// repeating writes that landed, and logged once.
func TestEditionFix_ResumesAMoveThatStoppedPartWay(t *testing.T) {
	for _, tc := range []struct {
		name      string
		setup     func(f *fakeFixer, store *state.Store)
		wantCalls []string
	}{
		{"before any write", func(*fakeFixer, *state.Store) {},
			[]string{"entry 101 edition 10", "read 901 edition 10", "read 903 edition 10"}},
		{"after the entry moved", func(f *fakeFixer, _ *state.Store) { f.setEntry(1, 10) },
			[]string{"read 901 edition 10", "read 903 edition 10"}},
		{"after one of the reads moved", func(f *fakeFixer, _ *state.Store) { f.setEntry(1, 10); f.setRead(101, 901, 10) },
			[]string{"read 903 edition 10"}},
		{"after every write, before logging", func(f *fakeFixer, _ *state.Store) {
			f.setEntry(1, 10)
			f.setRead(101, 901, 10)
			f.setRead(101, 903, 10)
		}, nil},
		{"after logging, before the queue recorded it", func(f *fakeFixer, store *state.Store) {
			f.setEntry(1, 10)
			f.setRead(101, 901, 10)
			f.setRead(101, 903, 10)
			store.ReplaceActionKind(state.SyncAction{ASIN: "A1", Kind: state.ActionEditionFixed, UserBookID: 101, PrevEditionID: 7, SetEditionID: 10, MovedReadIDs: []int64{901, 903}})
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, store, f := newFixServer(t)
			f.reads[101] = append(f.reads[101], hardcover.ReadEdition{ID: 903, EditionID: i64(7)})
			startMove(t, srv, store, 901, 903)
			tc.setup(f, store)
			drainFixes(srv)
			if fmt.Sprint(f.calls) != fmt.Sprint(tc.wantCalls) {
				t.Errorf("calls = %v, want %v", f.calls, tc.wantCalls)
			}
			fx, _ := store.EditionFixFor("A1")
			acts := fixActions(t, store, "A1")
			if fx.Status != state.FixDone || fmt.Sprint(fx.MovedReadIDs) != "[901 903]" || len(acts) != 1 || fmt.Sprint(acts[0].MovedReadIDs) != "[901 903]" {
				t.Errorf("fix = %+v actions %+v, want done, both reads moved, logged once", fx, acts)
			}
			if f.readOn(101, 902) != 5 {
				t.Error("the read the user put on edition 5 moved")
			}
		})
	}
}

// A move that stopped part way, where the user then picked a third
// edition, is left as it is and flagged; one that hadn't moved anything is
// simply left alone.
func TestEditionFix_ResumeLeavesAThirdEditionAlone(t *testing.T) {
	srv, store, f := newFixServer(t)
	startMove(t, srv, store, 901)
	f.setEntry(1, 6)
	drainFixes(srv)
	if fx, _ := store.EditionFixFor("A1"); fx.Status != state.FixSkipped || len(f.calls) != 0 {
		t.Errorf("fix = %+v calls %v, want skipped with nothing written", fx, f.calls)
	}
}

// An error from Hardcover doesn't prove the write didn't land.
func TestEditionFix_EntryWriteThatLandedDespiteAnError(t *testing.T) {
	srv, store, f := newFixServer(t)
	f.landThenFail = "entry 101 edition 10"
	postJSON(t, srv, "/api/edition-fixes", queueA1)
	drainFixes(srv)
	fx, _ := store.EditionFixFor("A1")
	if fx.Status != state.FixDone || f.readOn(101, 901) != 10 || len(fixActions(t, store, "A1")) != 1 {
		t.Errorf("fix = %+v, want done with the read moved and the move logged", fx)
	}
}

func TestEditionFix_EntryWriteThatFailedCleanlyCanStartOver(t *testing.T) {
	srv, store, f := newFixServer(t)
	f.failOn = "entry 101 edition 10"
	postJSON(t, srv, "/api/edition-fixes", queueA1)
	drainFixes(srv)
	fx, _ := store.EditionFixFor("A1")
	if fx.Status != state.FixFailed || fx.Phase != state.PhaseNone || len(fixActions(t, store, "A1")) != 0 {
		t.Fatalf("fix = %+v, want failed, not started, nothing logged", fx)
	}
	// It shows in the preview again, and can be queued again.
	f.failOn = ""
	if got := decodeJSON[editionFixResponse](t, postJSON(t, srv, "/api/edition-fixes", queueA1)); got.Added != 1 {
		t.Errorf("queue again = %+v", got)
	}
}

// Review P2 #5: a read that won't move leaves the fix needing attention,
// not done; Clear finished keeps it; Retry moves only what's left, and
// leaves a read the user has moved meanwhile.
func TestEditionFix_PartialMoveNeedsAttentionAndRetries(t *testing.T) {
	for _, failing := range []int64{901, 903} { // the first read, a middle one
		t.Run(fmt.Sprint(failing), func(t *testing.T) {
			srv, store, f := newFixServer(t)
			f.reads[101] = append(f.reads[101], hardcover.ReadEdition{ID: 903, EditionID: i64(7)}, hardcover.ReadEdition{ID: 904, EditionID: i64(7)})
			f.failOn = fmt.Sprintf("read %d edition 10", failing)
			postJSON(t, srv, "/api/edition-fixes", queueA1)
			drainFixes(srv)
			list := decodeJSON[editionFixesDTO](t, getJSON(t, srv, "/api/edition-fixes"))
			it := list.Items[0]
			wantMoved := map[int64]int{901: 0, 903: 1}[failing]
			if it.Status != state.FixPartial || list.Done != 0 || list.Partial != 1 || it.MovedReads != wantMoved || it.PendingReads != 3-wantMoved {
				t.Fatalf("list = %+v, want one partial with %d moved", list, wantMoved)
			}
			postJSON(t, srv, "/api/edition-fixes/clear", ``)
			if l := decodeJSON[editionFixesDTO](t, getJSON(t, srv, "/api/edition-fixes")); len(l.Items) != 1 {
				t.Fatalf("Clear finished dropped the partial fix")
			}
			if acts := fixActions(t, store, "A1"); len(acts) != 1 || len(acts[0].MovedReadIDs) != wantMoved {
				t.Errorf("logged %+v, want the %d moved read(s) recorded for Put back", acts, wantMoved)
			}
			// The user moves read 904 themselves before the retry.
			f.setRead(101, 904, 12)
			f.failOn, f.calls = "", nil
			if rec := postJSON(t, srv, "/api/edition-fixes/A1/retry", ``); rec.Code != http.StatusNoContent {
				t.Fatalf("retry = %d %s", rec.Code, rec.Body)
			}
			drainFixes(srv)
			want := map[int64][]string{
				901: {"read 901 edition 10", "read 903 edition 10"},
				903: {"read 903 edition 10"},
			}[failing]
			if fmt.Sprint(f.calls) != fmt.Sprint(want) {
				t.Errorf("retry calls = %v, want %v", f.calls, want)
			}
			fx, _ := store.EditionFixFor("A1")
			if fx.Status != state.FixDone || f.readOn(101, 904) != 12 {
				t.Errorf("fix = %+v, read 904 on %d; want done and the user's edition kept", fx, f.readOn(101, 904))
			}
		})
	}
}

func TestEditionFix_PutBackAfterAPartialMove(t *testing.T) {
	srv, store, f := newFixServer(t)
	f.reads[101] = append(f.reads[101], hardcover.ReadEdition{ID: 903, EditionID: i64(7)})
	f.failOn = "read 903 edition 10"
	postJSON(t, srv, "/api/edition-fixes", queueA1)
	drainFixes(srv)
	f.failOn, f.calls = "", nil
	if rec := postJSON(t, srv, "/api/edition-fixes/A1/put-back", ``); rec.Code != http.StatusNoContent {
		t.Fatalf("put back = %d %s", rec.Code, rec.Body)
	}
	if want := "[read 901 edition 7 entry 101 edition 7]"; fmt.Sprint(f.calls) != want {
		t.Errorf("calls = %v, want %s", f.calls, want)
	}
	if fx, _ := store.EditionFixFor("A1"); fx.Status != state.FixRestored || len(fixActions(t, store, "A1")) != 0 {
		t.Errorf("fix = %+v, want restored and its log cleared", fx)
	}
}

// Put back that fails part way keeps the fix and its log; trying again
// finishes it.
func TestEditionFix_PutBackRetriesAfterAFailure(t *testing.T) {
	srv, store, f := newFixServer(t)
	postJSON(t, srv, "/api/edition-fixes", queueA1)
	drainFixes(srv)
	f.failOn = "read 901 edition 7"
	if rec := postJSON(t, srv, "/api/edition-fixes/A1/put-back", ``); rec.Code != http.StatusBadGateway {
		t.Fatalf("put back = %d, want 502", rec.Code)
	}
	if fx, _ := store.EditionFixFor("A1"); fx.Status != state.FixDone || len(fixActions(t, store, "A1")) != 1 || *f.books[1].EditionID != 10 {
		t.Fatalf("after the failure: fix %+v, entry on %d; want still moved, logged, entry on 10", fx, *f.books[1].EditionID)
	}
	f.failOn = ""
	if rec := postJSON(t, srv, "/api/edition-fixes/A1/put-back", ``); rec.Code != http.StatusNoContent {
		t.Fatalf("retry = %d %s", rec.Code, rec.Body)
	}
	if *f.books[1].EditionID != 7 || f.readOn(101, 901) != 7 {
		t.Errorf("entry %d read %d, want both on 7", *f.books[1].EditionID, f.readOn(101, 901))
	}
}

// Review P1 #4: the app's insert log names entry 101, but the user
// deleted it and added the book again by hand as 999. That entry is
// theirs.
func TestEditionFix_ReaddedEntryIsTheUsers(t *testing.T) {
	srv, store, f := newFixServer(t)
	f.books[1] = hardcover.UserBook{ID: 999, BookID: 1, EditionID: i64(7)}
	f.reads[999] = f.reads[101]
	p := decodeJSON[editionFixPreview](t, getJSON(t, srv, "/api/edition-fixes/preview"))
	if len(p.Books) != 0 || p.OwnHidden != 2 {
		t.Fatalf("default preview = %+v, want the re-added entry left out with the user's own", p)
	}
	p = decodeJSON[editionFixPreview](t, getJSON(t, srv, "/api/edition-fixes/preview?own=1"))
	if len(p.Books) != 2 || p.Books[0].ASIN != "A1" || p.Books[0].Created {
		t.Fatalf("preview with own = %+v, want A1 as the user's", p)
	}
	// Without "include my own", even a request naming it moves nothing.
	if got := decodeJSON[editionFixResponse](t, postJSON(t, srv, "/api/edition-fixes", `{"books":[{"asin":"A1","userBookId":999,"fromEditionId":7,"toEditionId":10}]}`)); got.Added != 0 {
		t.Errorf("queued without includeOwn: %+v", got)
	}
	if got := decodeJSON[editionFixResponse](t, postJSON(t, srv, "/api/edition-fixes", `{"includeOwn":true,"books":[{"asin":"A1","userBookId":999,"fromEditionId":7,"toEditionId":10}]}`)); got.Added != 1 {
		t.Errorf("queued with includeOwn: %+v", got)
	}
	if fx, _ := store.EditionFixFor("A1"); fx.Created {
		t.Error("the fix records the re-added entry as the app's")
	}
}

// The entry changes between the preview and the confirm: skipped.
func TestEditionFix_EntryReplacedBetweenPreviewAndConfirm(t *testing.T) {
	srv, _, f := newFixServer(t)
	f.books[1] = hardcover.UserBook{ID: 999, BookID: 1, EditionID: i64(7)}
	if got := decodeJSON[editionFixResponse](t, postJSON(t, srv, "/api/edition-fixes", `{"includeOwn":true,"books":[{"asin":"A1","userBookId":101,"fromEditionId":7,"toEditionId":10}]}`)); got.Added != 0 || got.Skipped != 1 {
		t.Errorf("queue = %+v, want skipped", got)
	}
}

// Review P2 #6: an entry with no edition can't be put back to "none", so
// it is listed apart and never queued.
func TestEditionFix_NoEditionIsListedApartAndNotMoved(t *testing.T) {
	srv, _, f := newFixServer(t)
	f.books[1] = hardcover.UserBook{ID: 101, BookID: 1}
	p := decodeJSON[editionFixPreview](t, getJSON(t, srv, "/api/edition-fixes/preview"))
	if len(p.Books) != 0 || len(p.NoEdition) != 1 || p.NoEdition[0].ASIN != "A1" {
		t.Fatalf("preview = %+v, want A1 under noEdition only", p)
	}
	if got := decodeJSON[editionFixResponse](t, postJSON(t, srv, "/api/edition-fixes", `{"books":[{"asin":"A1","userBookId":101,"fromEditionId":null,"toEditionId":10}]}`)); got.Added != 0 {
		t.Errorf("queued a book with no edition: %+v", got)
	}
}

// Review P2 #7: one confirm moves a bounded batch.
func TestEditionFix_BatchLimit(t *testing.T) {
	srv, _, _ := newFixServer(t)
	if p := decodeJSON[editionFixPreview](t, getJSON(t, srv, "/api/edition-fixes/preview")); p.BatchLimit != maxEditionFixBatch {
		t.Errorf("batch limit = %d", p.BatchLimit)
	}
	var b strings.Builder
	b.WriteString(`{"books":[`)
	for i := 0; i <= maxEditionFixBatch; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `{"asin":"B%09d","userBookId":%d,"fromEditionId":1234567,"toEditionId":7654321}`, i, 1000000+i)
	}
	b.WriteString(`]}`)
	if b.Len() > 256<<10 {
		t.Fatalf("a batch over the limit is %d bytes, past the body limit: the count check isn't what's tested", b.Len())
	}
	if rec := postJSON(t, srv, "/api/edition-fixes", b.String()); rec.Code != http.StatusBadRequest {
		t.Errorf("%d books = %d, want 400", maxEditionFixBatch+1, rec.Code)
	}
}

// Review P3 #8: the earlier edition's format is kept through the move.
func TestEditionFix_KeepsTheEarlierFormat(t *testing.T) {
	srv, store, f := newFixServer(t)
	f.books[1] = hardcover.UserBook{ID: 101, BookID: 1, EditionID: i64(7), Audiobook: true} // another audiobook edition
	p := decodeJSON[editionFixPreview](t, getJSON(t, srv, "/api/edition-fixes/preview?own=1"))
	if p.Books[0].FromFormat != state.FormatAudiobook || p.Books[1].FromFormat != state.FormatOther {
		t.Fatalf("preview formats = %q %q", p.Books[0].FromFormat, p.Books[1].FromFormat)
	}
	postJSON(t, srv, "/api/edition-fixes", queueA1)
	drainFixes(srv)
	list := decodeJSON[editionFixesDTO](t, getJSON(t, srv, "/api/edition-fixes"))
	if list.Items[0].FromFormat != state.FormatAudiobook {
		t.Errorf("history format = %q, want audiobook", list.Items[0].FromFormat)
	}
	// A fix recorded before the format was kept reads as unknown.
	store.QueueEditionFixes([]state.EditionFix{{ASIN: "A2", UserBookID: 102, FromEditionID: i64(8), ToEditionID: 20}})
	list = decodeJSON[editionFixesDTO](t, getJSON(t, srv, "/api/edition-fixes"))
	if list.Items[1].FromFormat != state.FormatUnknown {
		t.Errorf("legacy format = %q, want unknown", list.Items[1].FromFormat)
	}
}

// The audiobook edition linked to the book changed after it was queued:
// the move doesn't go ahead to the old target.
func TestEditionFix_TargetChangedAfterQueueing(t *testing.T) {
	srv, store, f := newFixServer(t)
	postJSON(t, srv, "/api/edition-fixes", queueA1)
	store.SetEdition(state.EditionRecord{ASIN: "A1", BookID: 1, EditionID: i64(11), Audiobook: true, ASINLinked: true})
	drainFixes(srv)
	if fx, _ := store.EditionFixFor("A1"); fx.Status != state.FixSkipped || len(f.calls) != 0 {
		t.Errorf("fix = %+v calls %v, want skipped", fx, f.calls)
	}
}

// Remove forgets the book, which drops its fix, so the worker has nothing
// left to run for it.
func TestEditionFix_DroppedByForgetIsNotRun(t *testing.T) {
	srv, store, f := newFixServer(t)
	postJSON(t, srv, "/api/edition-fixes", queueA1)
	store.Forget("A1")
	drainFixes(srv)
	if len(f.calls) != 0 {
		t.Errorf("calls = %v, want none", f.calls)
	}
}

// Not wanted part way through a move: it stops, keeping what moved.
func TestEditionFix_NotWantedPartWayStops(t *testing.T) {
	srv, store, f := newFixServer(t)
	startMove(t, srv, store, 901)
	f.setEntry(1, 10)
	store.SeeReviewBook(state.ReviewBook{ASIN: "A1"})
	store.SetDecision([]string{"A1"}, state.DecisionNotWanted)
	drainFixes(srv)
	if fx, _ := store.EditionFixFor("A1"); fx.Status != state.FixPartial || len(f.calls) != 0 {
		t.Errorf("fix = %+v calls %v, want partial with nothing more written", fx, f.calls)
	}
}

// After a partial move the user puts the entry back on its old edition
// themselves: Retry doesn't move it again.
func TestEditionFix_RetryRespectsAnEntryTheUserMovedBack(t *testing.T) {
	srv, store, f := newFixServer(t)
	f.reads[101] = append(f.reads[101], hardcover.ReadEdition{ID: 903, EditionID: i64(7)})
	f.failOn = "read 903 edition 10"
	postJSON(t, srv, "/api/edition-fixes", queueA1)
	drainFixes(srv)
	f.setEntry(1, 7)
	f.failOn, f.calls = "", nil
	postJSON(t, srv, "/api/edition-fixes/A1/retry", ``)
	drainFixes(srv)
	if fx, _ := store.EditionFixFor("A1"); fx.Status != state.FixPartial || len(f.calls) != 0 {
		t.Errorf("fix = %+v calls %v, want still needing attention, nothing written", fx, f.calls)
	}
}
