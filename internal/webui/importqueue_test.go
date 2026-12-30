package webui

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	gosync "sync"
	"testing"
	"time"

	"github.com/kbuechl/audible-hardcover-sync/internal/hardcover"
	"github.com/kbuechl/audible-hardcover-sync/internal/state"
)

func postJSON(t *testing.T, srv *Server, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

// drain runs every import that is due now, as the worker would.
func drain(srv *Server) {
	for srv.runNextImport(context.Background()) {
	}
}

func queued(t *testing.T, store *state.Store, asin string) state.ImportItem {
	t.Helper()
	it, err := store.QueuedImport(asin)
	if err != nil || it == nil {
		t.Fatalf("QueuedImport(%s) = %v, %v", asin, it, err)
	}
	return *it
}

func TestImportQueue_AddQueuesAndTheWorkerImports(t *testing.T) {
	store := newTestStore(t)
	store.Upsert(state.BookState{ASIN: "B08GB58KD5", Title: "Dune", Author: "Frank Herbert", Unmatched: true})
	imp := &fakeImporter{res: hardcover.AudibleImport{Status: "created", BookID: 10, EditionID: 55, Slug: "dune", Linked: true}}
	srv := New(store, imp)

	rec := postImport(t, srv, `{"asin":"B08GB58KD5"}`)
	got := decodeJSON[importItemDTO](t, rec)
	if rec.Code != http.StatusOK || got.Status != state.ImportQueued || got.Position != 1 || got.Title != "Dune" {
		t.Fatalf("Add = %d %+v, want queued first", rec.Code, got)
	}
	if len(imp.imports) != 0 {
		t.Fatalf("imports = %d before the worker ran, want 0", len(imp.imports))
	}
	drain(srv)
	it := queued(t, store, "B08GB58KD5")
	if it.Status != state.ImportDone || it.ResultBookID != 10 || it.EditionID != 55 || it.Slug != "dune" || !it.Linked {
		t.Errorf("item = %+v, want done on book 10", it)
	}
	if bs, _ := store.Get("B08GB58KD5"); bs.HardcoverBookID == nil || *bs.HardcoverBookID != 10 {
		t.Errorf("state = %+v, want matched to 10", bs)
	}
	// Pressing Add on a book that is waiting keeps one queue entry.
	postImport(t, srv, `{"asin":"B08GB58KD5"}`)
	postImport(t, srv, `{"asin":"B08GB58KD5"}`)
	if q, _ := store.ImportQueue(); len(q) != 1 {
		t.Errorf("queue = %+v, want one entry", q)
	}
}

// overlapImporter records whether two imports ever ran at once.
type overlapImporter struct {
	fakeImporter
	mu       gosync.Mutex
	running  int
	overlaps int
	order    []string
}

func (o *overlapImporter) ImportAudible(ctx context.Context, asin string, bookID *int64) (hardcover.AudibleImport, error) {
	o.mu.Lock()
	o.running++
	if o.running > 1 {
		o.overlaps++
	}
	o.order = append(o.order, asin)
	o.mu.Unlock()
	time.Sleep(5 * time.Millisecond)
	o.mu.Lock()
	o.running--
	o.mu.Unlock()
	return hardcover.AudibleImport{BookID: 10, EditionID: 55, Linked: true}, nil
}

func TestImportQueue_OneAtATimeInOrder(t *testing.T) {
	store := newTestStore(t)
	asins := []string{"B000000001", "B000000002", "B000000003"}
	for _, a := range asins {
		store.Upsert(state.BookState{ASIN: a, Title: a, Unmatched: true})
	}
	imp := &overlapImporter{}
	srv := New(store, imp).WithService(&fakeService{}, context.Background(), nil)
	srv.testImporter = imp
	for _, a := range asins {
		postImport(t, srv, `{"asin":"`+a+`"}`)
		time.Sleep(time.Millisecond)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv.StartImportQueue(ctx)
	srv.wakeImportQueue()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if q, _ := srv.importQueueDTO(); q.Done == 3 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if q, _ := srv.importQueueDTO(); q.Done != 3 {
		t.Fatalf("queue = %+v, want all 3 done", q)
	}
	imp.mu.Lock()
	defer imp.mu.Unlock()
	if imp.overlaps != 0 || strings.Join(imp.order, ",") != strings.Join(asins, ",") {
		t.Errorf("overlaps = %d, order = %v; want none, in queue order", imp.overlaps, imp.order)
	}
}

func TestImportQueue_WaitsOutALongSync(t *testing.T) {
	// The old per-request import gave up after three minutes behind a
	// sync. The queue keeps waiting.
	store := newTestStore(t)
	store.Upsert(state.BookState{ASIN: "B08GB58KD5", Title: "Dune", Unmatched: true})
	imp := &fakeImporter{res: hardcover.AudibleImport{BookID: 10, EditionID: 55, Linked: true}}
	svc := &fakeService{}
	svc.syncRuns.Store(3)
	srv := New(store, imp).WithService(svc, context.Background(), nil)
	srv.testImporter = imp
	postImport(t, srv, `{"asin":"B08GB58KD5"}`)
	drain(srv)
	if it := queued(t, store, "B08GB58KD5"); it.Status != state.ImportDone || len(imp.imports) != 1 {
		t.Errorf("item = %+v, imports = %d; want done after the sync", it, len(imp.imports))
	}
}

func TestImportQueue_PendingIsCheckedLaterNotReimported(t *testing.T) {
	old := importPendingRecheck
	importPendingRecheck = time.Hour
	t.Cleanup(func() { importPendingRecheck = old })
	store := newTestStore(t)
	store.Upsert(state.BookState{ASIN: "B08GB58KD5", Title: "Dune", Unmatched: true})
	imp := &fakeImporter{res: hardcover.AudibleImport{Pending: true}}
	srv := New(store, imp)
	postImport(t, srv, `{"asin":"B08GB58KD5"}`)
	drain(srv)
	it := queued(t, store, "B08GB58KD5")
	if it.Status != state.ImportChecking || !strings.Contains(it.Message, "still fetching") || it.NextTryAt.Before(time.Now().Add(time.Minute)) {
		t.Fatalf("item = %+v, want queued to be checked later", it)
	}
	// When its turn comes again it is only checked.
	imp.res = hardcover.AudibleImport{BookID: 10, EditionID: 55, Linked: true}
	if _, err := srv.store.NextImport(time.Now().Add(2 * time.Hour)); err != nil {
		t.Fatal(err)
	}
	srv.runQueuedImport(context.Background(), queued(t, store, "B08GB58KD5"))
	if it := queued(t, store, "B08GB58KD5"); it.Status != state.ImportDone {
		t.Errorf("item = %+v, want done", it)
	}
	if len(imp.imports) != 1 || len(imp.checks) != 1 {
		t.Errorf("imports = %d, checks = %d; want 1 import then 1 check", len(imp.imports), len(imp.checks))
	}
}

func TestImportQueue_UnreachableHardcoverIsRetriedThenFails(t *testing.T) {
	old := importRetryAfter
	importRetryAfter = -time.Second // due again at once
	t.Cleanup(func() { importRetryAfter = old })
	store := newTestStore(t)
	store.Upsert(state.BookState{ASIN: "B08GB58KD5", Title: "Dune", Unmatched: true})
	imp := &fakeImporter{err: errors.New("connection reset")}
	srv := New(store, imp)
	postImport(t, srv, `{"asin":"B08GB58KD5"}`)
	drain(srv)
	it := queued(t, store, "B08GB58KD5")
	if it.Status != state.ImportFailed || it.Attempts != maxImportAttempts {
		t.Errorf("item = %+v, want failed after %d tries", it, maxImportAttempts)
	}
	// The first try imported; every later one only checked.
	if len(imp.imports) != 1 || len(imp.checks) != maxImportAttempts-1 {
		t.Errorf("imports = %d, checks = %d", len(imp.imports), len(imp.checks))
	}
}

func TestImportQueue_FailureIsRecordedNotRetried(t *testing.T) {
	store := newTestStore(t)
	store.Upsert(state.BookState{ASIN: "B08GB58KD5", Title: "Dune", Unmatched: true})
	imp := &fakeImporter{err: hardcover.ErrInsufficientScope}
	srv := New(store, imp)
	postImport(t, srv, `{"asin":"B08GB58KD5"}`)
	drain(srv)
	it := queued(t, store, "B08GB58KD5")
	if it.Status != state.ImportFailed || !strings.Contains(it.Message, "write:catalog:append") || it.Attempts != 1 {
		t.Errorf("item = %+v, want failed once with the scope message", it)
	}
}

func TestImportQueue_MatchChangedWhileQueued(t *testing.T) {
	store := newTestStore(t)
	store.Upsert(state.BookState{ASIN: "B08GB58KD5", Title: "Dune", Author: "Frank Herbert", Unmatched: true})
	imp := &fakeImporter{res: hardcover.AudibleImport{BookID: 10, EditionID: 55}}
	srv := New(store, imp)
	postImport(t, srv, `{"asin":"B08GB58KD5"}`)
	other := int64(99)
	store.Upsert(state.BookState{ASIN: "B08GB58KD5", Title: "Dune", HardcoverBookID: &other})
	drain(srv)
	if it := queued(t, store, "B08GB58KD5"); it.Status != state.ImportFailed || !strings.Contains(it.Message, "match changed") {
		t.Errorf("item = %+v, want failed because the match changed", it)
	}
	if len(imp.imports) != 0 {
		t.Errorf("imports = %d, want none", len(imp.imports))
	}
}

func TestImportQueue_NotWantedDropsAWaitingImport(t *testing.T) {
	store := newTestStore(t)
	store.Upsert(state.BookState{ASIN: "B08GB58KD5", Title: "Dune", Unmatched: true})
	store.SeeReviewBook(state.ReviewBook{ASIN: "B08GB58KD5", Title: "Dune"})
	imp := &fakeImporter{}
	srv := New(store, imp).WithService(&fakeService{}, context.Background(), nil)
	postImport(t, srv, `{"asin":"B08GB58KD5"}`)
	req := httptest.NewRequest(http.MethodPut, "/api/review/decision", strings.NewReader(`{"asins":["B08GB58KD5"],"decision":"not_wanted"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("Not wanted = %d %s", rec.Code, rec.Body)
	}
	if it, _ := store.QueuedImport("B08GB58KD5"); it != nil {
		t.Errorf("queue item = %+v, want dropped", it)
	}
}

func TestImportQueue_SkipsANotWantedBook(t *testing.T) {
	store := newTestStore(t)
	store.Upsert(state.BookState{ASIN: "B08GB58KD5", Title: "Dune", Unmatched: true})
	imp := &fakeImporter{}
	srv := New(store, imp)
	postImport(t, srv, `{"asin":"B08GB58KD5"}`)
	store.SeeReviewBook(state.ReviewBook{ASIN: "B08GB58KD5"})
	store.SetDecision([]string{"B08GB58KD5"}, state.DecisionNotWanted)
	drain(srv)
	if it := queued(t, store, "B08GB58KD5"); it.Status != state.ImportFailed || len(imp.imports) != 0 {
		t.Errorf("item = %+v, imports = %d; want skipped", it, len(imp.imports))
	}
}

func TestImportQueue_BusyBookWaits(t *testing.T) {
	store := newTestStore(t)
	store.Upsert(state.BookState{ASIN: "B08GB58KD5", Title: "Dune", Unmatched: true})
	imp := &fakeImporter{}
	srv := New(store, imp)
	postImport(t, srv, `{"asin":"B08GB58KD5"}`)
	release, _ := srv.claimBook("B08GB58KD5", "match")
	drain(srv)
	release()
	if it := queued(t, store, "B08GB58KD5"); it.Status != state.ImportQueued || len(imp.imports) != 0 {
		t.Errorf("item = %+v, want still queued while the book was busy", it)
	}
}

func TestImportQueue_ResumesAfterRestart(t *testing.T) {
	store := newTestStore(t)
	store.Upsert(state.BookState{ASIN: "B08GB58KD5", Title: "Dune", Unmatched: true})
	srv := New(store, &fakeImporter{})
	postImport(t, srv, `{"asin":"B08GB58KD5"}`)
	// The app stopped while this import ran.
	if _, err := store.NextImport(time.Now()); err != nil {
		t.Fatal(err)
	}
	store.SetPendingImport("B08GB58KD5", nil)

	imp := &fakeImporter{res: hardcover.AudibleImport{BookID: 10, EditionID: 55, Linked: true}}
	srv = New(store, imp)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv.StartImportQueue(ctx)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if it, _ := store.QueuedImport("B08GB58KD5"); it != nil && it.Status == state.ImportDone {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if it := queued(t, store, "B08GB58KD5"); it.Status != state.ImportDone {
		t.Fatalf("item = %+v, want done after the restart", it)
	}
	// It had reached Hardcover before the restart, so it was only checked.
	if len(imp.imports) != 0 || len(imp.checks) != 1 {
		t.Errorf("imports = %d, checks = %d; want a check only", len(imp.imports), len(imp.checks))
	}
}

func TestImportQueue_AddAllMissing(t *testing.T) {
	store := newTestStore(t)
	add := func(asin string, bookID int64) {
		store.Upsert(state.BookState{ASIN: asin, Title: asin, HardcoverBookID: &bookID})
		store.SetEdition(state.EditionRecord{ASIN: asin, BookID: bookID, Title: asin})
	}
	add("B000000001", 1)
	add("B000000002", 2)
	add("B000000003", 3) // Not wanted
	add("B000000004", 4) // landed elsewhere before
	add("B000000005", 5) // import pending
	store.SeeReviewBook(state.ReviewBook{ASIN: "B000000003"})
	store.SetDecision([]string{"B000000003"}, state.DecisionNotWanted)
	other := int64(40)
	store.SetImportConflict(state.ImportConflict{ASIN: "B000000004", BookID: &other})
	store.SetPendingImport("B000000005", nil)
	imp := &fakeImporter{}
	srv := New(store, imp)
	get := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec
	}

	preview := decodeJSON[addMissingPreview](t, get("/api/import-queue/add-missing"))
	if len(preview.Books) != 2 || preview.NotWanted != 1 || preview.Elsewhere != 1 || preview.Pending != 1 {
		t.Fatalf("preview = %+v, want 2 books, 1 Not wanted, 1 elsewhere, 1 pending", preview)
	}
	// Another book becomes eligible after the preview: confirming the
	// preview queues only the two it showed.
	add("B000000006", 6)
	body := `{"books":[{"asin":"B000000001","hardcoverBookId":1},{"asin":"B000000002","hardcoverBookId":2}]}`
	rec := postJSON(t, srv, "/api/import-queue/add-missing", body)
	got := decodeJSON[addMissingResponse](t, rec)
	if rec.Code != http.StatusOK || got.Added != 2 || got.Skipped != 0 {
		t.Fatalf("Add all missing = %d %+v, want 2 added", rec.Code, got)
	}
	if it, _ := store.QueuedImport("B000000006"); it != nil {
		t.Errorf("unconfirmed book queued: %+v", it)
	}
	// Confirming again: both are waiting already.
	if got = decodeJSON[addMissingResponse](t, postJSON(t, srv, "/api/import-queue/add-missing", body)); got.Added != 0 || got.Skipped != 2 {
		t.Errorf("second press = %+v, want both skipped", got)
	}
	// A book matched to another Hardcover book since the preview, a Not
	// wanted one, and one never shown are skipped.
	body = `{"books":[{"asin":"B000000006","hardcoverBookId":99},{"asin":"B000000003","hardcoverBookId":3},{"asin":"B000000404","hardcoverBookId":4}]}`
	if got = decodeJSON[addMissingResponse](t, postJSON(t, srv, "/api/import-queue/add-missing", body)); got.Added != 0 || got.Skipped != 3 {
		t.Errorf("changed books = %+v, want all 3 skipped", got)
	}
	q := decodeJSON[importQueueDTO](t, get("/api/import-queue"))
	if q.Queued != 2 || len(q.Items) != 2 || q.Items[0].Position != 1 || q.Items[1].Position != 2 {
		t.Errorf("queue = %+v, want two waiting in order", q)
	}
	// Each import is anchored to the book's match.
	imp.res = hardcover.AudibleImport{BookID: 1, EditionID: 11, Linked: true}
	srv.runNextImport(context.Background())
	if len(imp.imports) != 1 || imp.imports[0] == nil || *imp.imports[0] != 1 {
		t.Errorf("imports = %v, want one on book 1", imp.imports)
	}
	if rec := postJSON(t, srv, "/api/import-queue/add-missing", `{"books":[]}`); rec.Code != http.StatusBadRequest {
		t.Errorf("empty confirm = %d, want 400", rec.Code)
	}
	// The refusal of a cross-site request holds here too.
	req := httptest.NewRequest(http.MethodPost, "/api/import-queue/add-missing", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("cross-site Add all missing = %d, want 403", rec.Code)
	}
}

func TestImportQueue_CancelAndClear(t *testing.T) {
	store := newTestStore(t)
	for _, a := range []string{"B000000001", "B000000002", "B000000003"} {
		store.Upsert(state.BookState{ASIN: a, Title: a, Unmatched: true})
	}
	imp := &fakeImporter{err: hardcover.ErrImportFailed}
	srv := New(store, imp)
	for _, a := range []string{"B000000001", "B000000002", "B000000003"} {
		postImport(t, srv, `{"asin":"`+a+`"}`)
		time.Sleep(time.Millisecond)
	}
	srv.runNextImport(context.Background()) // B000000001 fails
	if rec := postJSON(t, srv, "/api/import-queue/B000000002/cancel", ``); rec.Code != http.StatusNoContent {
		t.Errorf("cancel one = %d %s", rec.Code, rec.Body)
	}
	if rec := postJSON(t, srv, "/api/import-queue/B000000001/cancel", ``); rec.Code != http.StatusConflict {
		t.Errorf("cancel finished = %d, want 409", rec.Code)
	}
	if got := decodeJSON[map[string]int](t, postJSON(t, srv, "/api/import-queue/cancel", ``)); got["cancelled"] != 1 || got["carryOn"] != 0 {
		t.Errorf("cancel rest = %v, want 1 cancelled", got)
	}
	// Clear keeps a failed import: it still needs the user.
	if rec := postJSON(t, srv, "/api/import-queue/clear", ``); rec.Code != http.StatusNoContent {
		t.Errorf("clear = %d", rec.Code)
	}
	if q, _ := store.ImportQueue(); len(q) != 1 {
		t.Errorf("queue = %+v, want the failed import kept", q)
	}
	if rec := postJSON(t, srv, "/api/import-queue/B000000001/remove", ``); rec.Code != http.StatusNoContent {
		t.Errorf("remove = %d %s", rec.Code, rec.Body)
	}
	if q, _ := store.ImportQueue(); len(q) != 0 {
		t.Errorf("queue = %+v, want empty", q)
	}
}

func TestImportQueue_SentImportCantBeStopped(t *testing.T) {
	old := importPendingRecheck
	importPendingRecheck = time.Hour
	t.Cleanup(func() { importPendingRecheck = old })
	store := newTestStore(t)
	store.Upsert(state.BookState{ASIN: "B08GB58KD5", Title: "Dune", Unmatched: true})
	imp := &fakeImporter{res: hardcover.AudibleImport{Pending: true}}
	srv := New(store, imp)
	postImport(t, srv, `{"asin":"B08GB58KD5"}`)
	drain(srv) // sent; Hardcover is still fetching it
	if rec := postJSON(t, srv, "/api/import-queue/B08GB58KD5/cancel", ``); rec.Code != http.StatusConflict {
		t.Errorf("Don't add on a sent import = %d, want 409", rec.Code)
	}
	got := decodeJSON[map[string]int](t, postJSON(t, srv, "/api/import-queue/cancel", ``))
	if got["cancelled"] != 0 || got["carryOn"] != 1 {
		t.Errorf("Stop the rest = %v, want nothing cancelled and the sent import carrying on", got)
	}
	if it := queued(t, store, "B08GB58KD5"); it.Status != state.ImportChecking {
		t.Errorf("item = %+v, want still being checked", it)
	}
	q, _ := srv.importQueueDTO()
	if q.Checking != 1 || q.Items[0].Position != 0 {
		t.Errorf("queue = %+v, want one checking, with no place in line", q)
	}
}

func TestImportQueue_RestartAfterTheMatchWasSaved(t *testing.T) {
	// The import finished and saved the book's match, then the app stopped
	// before the queue recorded it. On restart the item is done, not
	// "match changed".
	store := newTestStore(t)
	store.Upsert(state.BookState{ASIN: "B08GB58KD5", Title: "Dune", Unmatched: true})
	imp := &fakeImporter{res: hardcover.AudibleImport{BookID: 10, EditionID: 55, Slug: "dune", Linked: true}}
	srv := New(store, imp)
	postImport(t, srv, `{"asin":"B08GB58KD5"}`)
	if rec := doImport(t, srv, `{"asin":"B08GB58KD5"}`); rec.Code != http.StatusOK {
		t.Fatalf("import = %d %s", rec.Code, rec.Body)
	}
	if _, err := store.NextImport(time.Now()); err != nil { // running when it stopped
		t.Fatal(err)
	}
	store.RequeueRunningImports()
	drain(srv)
	it := queued(t, store, "B08GB58KD5")
	if it.Status != state.ImportDone || it.ResultBookID != 10 || it.EditionID != 55 {
		t.Errorf("item = %+v, want done on book 10", it)
	}
	if len(imp.imports) != 1 {
		t.Errorf("imports = %d, want the one before the restart only", len(imp.imports))
	}
}

func TestImportQueue_PendingChecksDontUseTheFailureBudget(t *testing.T) {
	oldPending, oldRetry := importPendingRecheck, importRetryAfter
	importPendingRecheck, importRetryAfter = -time.Second, -time.Second
	t.Cleanup(func() { importPendingRecheck, importRetryAfter = oldPending, oldRetry })
	store := newTestStore(t)
	store.Upsert(state.BookState{ASIN: "B08GB58KD5", Title: "Dune", Unmatched: true})
	imp := &fakeImporter{res: hardcover.AudibleImport{Pending: true}}
	srv := New(store, imp)
	postImport(t, srv, `{"asin":"B08GB58KD5"}`)
	for i := 0; i < maxImportAttempts+2; i++ {
		srv.runNextImport(context.Background())
	}
	// The first time Hardcover can't be reached, the queue still retries.
	imp.res, imp.err = hardcover.AudibleImport{}, errors.New("connection reset")
	srv.runNextImport(context.Background())
	if it := queued(t, store, "B08GB58KD5"); it.Status != state.ImportChecking || it.Failures != 1 {
		t.Errorf("item = %+v, want checking again with 1 failure", it)
	}
}

func TestImportQueue_BookStaysFreeWhileWaitingForASync(t *testing.T) {
	store := newTestStore(t)
	store.Upsert(state.BookState{ASIN: "B08GB58KD5", Title: "Dune", Unmatched: true})
	imp := &fakeImporter{res: hardcover.AudibleImport{BookID: 10, EditionID: 55, Linked: true}}
	gate := make(chan struct{})
	srv := New(store, imp).WithService(&fakeService{exclusiveGate: gate}, context.Background(), nil)
	srv.testImporter = imp
	postImport(t, srv, `{"asin":"B08GB58KD5"}`)
	done := make(chan struct{})
	go func() { drain(srv); close(done) }()
	// The worker now waits for the sync lock. The book can still be changed.
	time.Sleep(20 * time.Millisecond)
	release, busy := srv.claimBook("B08GB58KD5", "decision")
	if busy != "" {
		t.Errorf("book busy with %q while the import waits for a sync, want free", busy)
	}
	release()
	close(gate)
	<-done
	if it := queued(t, store, "B08GB58KD5"); it.Status != state.ImportDone {
		t.Errorf("item = %+v, want done", it)
	}
}

func TestImportQueue_SentImportIsFollowedEvenIfNotWanted(t *testing.T) {
	old := importPendingRecheck
	importPendingRecheck = -time.Second
	t.Cleanup(func() { importPendingRecheck = old })
	store := newTestStore(t)
	store.Upsert(state.BookState{ASIN: "B08GB58KD5", Title: "Dune", Unmatched: true})
	store.SeeReviewBook(state.ReviewBook{ASIN: "B08GB58KD5"})
	imp := &fakeImporter{res: hardcover.AudibleImport{Pending: true}}
	srv := New(store, imp)
	postImport(t, srv, `{"asin":"B08GB58KD5"}`)
	srv.runNextImport(context.Background()) // sent, still fetching
	store.SetDecision([]string{"B08GB58KD5"}, state.DecisionNotWanted)
	imp.res = hardcover.AudibleImport{BookID: 10, EditionID: 55, Linked: true}
	srv.runNextImport(context.Background())
	if it := queued(t, store, "B08GB58KD5"); it.Status != state.ImportDone || len(imp.checks) != 1 {
		t.Errorf("item = %+v, checks = %d; want it checked to the end", it, len(imp.checks))
	}
}

func TestImportQueue_PlacesCountSentChecksAhead(t *testing.T) {
	store := newTestStore(t)
	for _, a := range []string{"B000000001", "B000000002"} {
		store.Upsert(state.BookState{ASIN: a, Title: a, Unmatched: true})
	}
	store.SetPendingImport("B000000001", nil) // sent before: queued as a check
	srv := New(store, &fakeImporter{})
	postImport(t, srv, `{"asin":"B000000001"}`)
	time.Sleep(time.Millisecond)
	postImport(t, srv, `{"asin":"B000000002"}`)
	q, _ := srv.importQueueDTO()
	if q.Checking != 1 || q.Items[0].Position != 0 || q.Items[1].Position != 2 {
		t.Errorf("queue = %+v, want the check unnumbered and the next import #2", q)
	}
}

// messageImporter records the queue item's message while the import runs.
type messageImporter struct {
	fakeImporter
	store *state.Store
	seen  string
}

func (m *messageImporter) ImportAudible(ctx context.Context, asin string, bookID *int64) (hardcover.AudibleImport, error) {
	if it, _ := m.store.QueuedImport(asin); it != nil {
		m.seen = it.Status + ": " + it.Message
	}
	return hardcover.AudibleImport{BookID: 10, EditionID: 55, Linked: true}, nil
}

func TestImportQueue_RunningImportSaysWhatItDoes(t *testing.T) {
	store := newTestStore(t)
	store.Upsert(state.BookState{ASIN: "B08GB58KD5", Title: "Dune", Unmatched: true})
	imp := &messageImporter{store: store}
	srv := New(store, imp)
	postImport(t, srv, `{"asin":"B08GB58KD5"}`)
	drain(srv)
	if imp.seen != "running: Sending it to Hardcover" {
		t.Errorf("while sending: %q, want running with a message", imp.seen)
	}
}
