package webui

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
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
	calls  []string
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
	want := []string{"entry 101 edition 7", "read 901 edition 7"}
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
	postJSON(t, srv, "/api/edition-fixes", `{"books":[
		{"asin":"A1","userBookId":101,"fromEditionId":7,"toEditionId":10},
		{"asin":"A2","userBookId":102,"fromEditionId":8,"toEditionId":20}]}`)
	store.NextEditionFix() // A1 was running when the app stopped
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
