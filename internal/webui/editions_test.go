package webui

import (
	"bytes"
	"context"
	"errors"
	"strings"
	gosync "sync"
	"time"

	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/kbuechl/audible-hardcover-sync/internal/hardcover"
	"github.com/kbuechl/audible-hardcover-sync/internal/state"
)

type fakeImporter struct {
	fakeSearcher
	mu      gosync.Mutex
	res     hardcover.AudibleImport
	err     error
	imports []*int64
	checks  []*int64
	// audible answers FindAudibleEdition; looks records its calls.
	audible *hardcover.AudibleImport
	looks   int
	// block, when set, holds ImportAudible until it is closed; started
	// is closed when ImportAudible begins.
	block, started chan struct{}
}

func (f *fakeImporter) ImportAudible(ctx context.Context, asin string, bookID *int64) (hardcover.AudibleImport, error) {
	f.mu.Lock()
	f.imports = append(f.imports, bookID)
	f.mu.Unlock()
	if f.started != nil {
		close(f.started)
	}
	if f.block != nil {
		<-f.block
	}
	return f.res, f.err
}

func (f *fakeImporter) CheckAudibleImport(ctx context.Context, asin string, bookID *int64) (hardcover.AudibleImport, error) {
	f.checks = append(f.checks, bookID)
	return f.res, f.err
}

func (f *fakeImporter) FindAudibleEdition(ctx context.Context, asin string, bookID *int64) (hardcover.AudibleImport, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.looks++
	if f.audible == nil {
		return hardcover.AudibleImport{}, false, nil
	}
	return *f.audible, true, nil
}

func postImport(t *testing.T, srv *Server, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/audible-import", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

func TestAudibleImport_UnmatchedBookIsMatchedToImport(t *testing.T) {
	store := newTestStore(t)
	store.Upsert(state.BookState{ASIN: "B08GB58KD5", Title: "Dune", Author: "Frank Herbert", Status: state.StatusInProgress, Unmatched: true})
	imp := &fakeImporter{res: hardcover.AudibleImport{Status: "created", BookID: 10, EditionID: 55, Slug: "dune", Linked: true}}
	srv := New(store, imp)

	rec := postImport(t, srv, `{"asin":"B08GB58KD5"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body)
	}
	got := decodeJSON[audibleImportResponse](t, rec)
	if got.Status != "added" || got.HardcoverBookID != 10 || got.EditionID != 55 {
		t.Errorf("response = %+v", got)
	}
	if len(imp.imports) != 1 || imp.imports[0] != nil {
		t.Errorf("imports = %v, want one unanchored import", imp.imports)
	}
	bs, _ := store.Get("B08GB58KD5")
	if bs.Unmatched || bs.HardcoverBookID == nil || *bs.HardcoverBookID != 10 || bs.Status != "" {
		t.Errorf("state = %+v, want matched to 10 with status cleared for the next sync", bs)
	}
	ed, _ := store.Edition("B08GB58KD5")
	if ed == nil || !ed.ASINLinked || ed.EditionID == nil || *ed.EditionID != 55 || ed.Title != "Dune" {
		t.Errorf("edition record = %+v, want linked edition 55", ed)
	}
}

func TestAudibleImport_AnchoredToMatchedBookKeepsStatus(t *testing.T) {
	store := newTestStore(t)
	id := int64(10)
	store.Upsert(state.BookState{ASIN: "B08GB58KD5", Status: state.StatusFinished, HardcoverBookID: &id})
	store.SetEdition(state.EditionRecord{ASIN: "B08GB58KD5", BookID: 10, Title: "Dune"})
	imp := &fakeImporter{res: hardcover.AudibleImport{Status: "loaded", BookID: 10, EditionID: 56, Linked: true}}
	srv := New(store, imp)

	if rec := postImport(t, srv, `{"asin":"B08GB58KD5","hardcoverBookId":10}`); rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body)
	}
	if len(imp.imports) != 1 || imp.imports[0] == nil || *imp.imports[0] != 10 {
		t.Errorf("imports = %v, want one anchored to book 10", imp.imports)
	}
	bs, _ := store.Get("B08GB58KD5")
	if bs.Status != state.StatusFinished {
		t.Errorf("status = %q, want it kept for a book that stays on the same Hardcover book", bs.Status)
	}
	if missing, _ := store.ListMissingAudio(); len(missing) != 0 {
		t.Errorf("ListMissingAudio() = %+v, want none after the import", missing)
	}
}

func TestAudibleImport_Errors(t *testing.T) {
	tests := []struct {
		name string
		err  error
		res  hardcover.AudibleImport
		want int
	}{
		{"missing scope", fmt.Errorf("x: %w", hardcover.ErrInsufficientScope), hardcover.AudibleImport{}, http.StatusForbidden},
		{"conflict", hardcover.ErrImportConflict, hardcover.AudibleImport{}, http.StatusConflict},
		{"failed", hardcover.ErrImportFailed, hardcover.AudibleImport{}, http.StatusBadGateway},
		{"pending", nil, hardcover.AudibleImport{Pending: true}, http.StatusAccepted},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := newTestStore(t)
			store.Upsert(state.BookState{ASIN: "B08GB58KD5", Status: state.StatusInProgress, Unmatched: true})
			srv := New(store, &fakeImporter{err: tt.err, res: tt.res})
			rec := postImport(t, srv, `{"asin":"B08GB58KD5"}`)
			if rec.Code != tt.want {
				t.Fatalf("status = %d, want %d (body %s)", rec.Code, tt.want, rec.Body)
			}
			if bs, _ := store.Get("B08GB58KD5"); !bs.Unmatched {
				t.Errorf("state = %+v, want still unmatched", bs)
			}
		})
	}
}

func TestAudibleImport_OnlyLibraryBooks(t *testing.T) {
	imp := &fakeImporter{}
	rec := postImport(t, New(newTestStore(t), imp), `{"asin":"B000000000"}`)
	if rec.Code != http.StatusNotFound || len(imp.imports) != 0 {
		t.Fatalf("status = %d, imports = %d; want 404 and no import", rec.Code, len(imp.imports))
	}
}

func TestAudibleImport_CheckDoesNotImport(t *testing.T) {
	store := newTestStore(t)
	store.Upsert(state.BookState{ASIN: "B08GB58KD5", Status: state.StatusInProgress, Unmatched: true})
	store.SetPendingImport("B08GB58KD5", nil)
	imp := &fakeImporter{res: hardcover.AudibleImport{BookID: 10, EditionID: 55}}
	if rec := postImport(t, New(store, imp), `{"asin":"B08GB58KD5","check":true}`); rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if len(imp.checks) != 1 || len(imp.imports) != 0 {
		t.Errorf("checks = %d, imports = %d; want a check only", len(imp.checks), len(imp.imports))
	}
}

func TestMissingEditionsListAndDismiss(t *testing.T) {
	store := newTestStore(t)
	id := int64(10)
	store.Upsert(state.BookState{ASIN: "B1", Status: state.StatusInProgress, HardcoverBookID: &id})
	store.SetEdition(state.EditionRecord{ASIN: "B1", BookID: 10, Title: "Dune", Slug: "dune", Audiobook: true})
	srv := New(store, &fakeSearcher{})

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/editions/missing", nil))
	got := decodeJSON[[]missingEditionDTO](t, rec)
	if len(got) != 1 || got[0].ASIN != "B1" || got[0].Slug != "dune" || !got[0].HasAudiobook {
		t.Fatalf("missing = %+v", got)
	}

	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/editions/B1/dismiss", nil))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("dismiss status = %d", rec.Code)
	}
	if missing, _ := store.ListMissingAudio(); len(missing) != 0 {
		t.Errorf("after dismiss = %+v", missing)
	}

}

func TestAudibleImport_AttachesToTheOneExistingBook(t *testing.T) {
	store := newTestStore(t)
	store.Upsert(state.BookState{ASIN: "B08GB58KD5", Title: "Dune", Author: "Frank Herbert", Status: state.StatusInProgress, Unmatched: true})
	imp := &fakeImporter{
		fakeSearcher: fakeSearcher{results: []hardcover.SearchResult{
			{ID: 10, Title: "Dune", AuthorNames: []string{"Frank Herbert"}},
			{ID: 11, Title: "Dune Messiah", AuthorNames: []string{"Frank Herbert"}},
			{ID: 12, Title: "Dune", AuthorNames: []string{"Someone Else"}},
		}},
		res: hardcover.AudibleImport{BookID: 10, EditionID: 55},
	}
	if rec := postImport(t, New(store, imp), `{"asin":"B08GB58KD5"}`); rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body)
	}
	if len(imp.imports) != 1 || imp.imports[0] == nil || *imp.imports[0] != 10 {
		t.Errorf("imports = %v, want one anchored to the existing book 10", imp.imports)
	}
	if ed, _ := store.Edition("B08GB58KD5"); ed == nil || ed.ASINLinked || !ed.Imported || ed.Dismissed {
		t.Errorf("edition record = %+v, want not linked, imported and not dismissed", ed)
	}
}

func TestAudibleImport_TwoExistingBooksStayUnanchored(t *testing.T) {
	store := newTestStore(t)
	store.Upsert(state.BookState{ASIN: "B08GB58KD5", Title: "Dune", Author: "Frank Herbert", Unmatched: true})
	imp := &fakeImporter{
		fakeSearcher: fakeSearcher{results: []hardcover.SearchResult{
			{ID: 10, Title: "Dune", AuthorNames: []string{"Frank Herbert"}},
			{ID: 13, Title: "Dune", AuthorNames: []string{"Frank Herbert"}},
		}},
		res: hardcover.AudibleImport{BookID: 10, EditionID: 55},
	}
	postImport(t, New(store, imp), `{"asin":"B08GB58KD5"}`)
	if len(imp.imports) != 1 || imp.imports[0] != nil {
		t.Errorf("imports = %v, want unanchored when two books fit", imp.imports)
	}
}

func TestAudibleImport_RefusesCrossSiteRequests(t *testing.T) {
	store := newTestStore(t)
	store.Upsert(state.BookState{ASIN: "B08GB58KD5", Unmatched: true})
	imp := &fakeImporter{res: hardcover.AudibleImport{BookID: 10, EditionID: 55}}
	srv := New(store, imp)
	for name, set := range map[string]func(*http.Request){
		"text/plain": func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") },
		"cross-site": func(r *http.Request) {
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Sec-Fetch-Site", "cross-site")
		},
		"foreign origin": func(r *http.Request) {
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Origin", "https://evil.example")
		},
	} {
		t.Run(name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/audible-import", bytes.NewBufferString(`{"asin":"B08GB58KD5"}`))
			set(req)
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, req)
			if rec.Code < 400 {
				t.Errorf("status = %d, want refused", rec.Code)
			}
		})
	}
	if len(imp.imports) != 0 {
		t.Errorf("imports = %d, want none", len(imp.imports))
	}

	// The app's own page passes.
	req := httptest.NewRequest(http.MethodPost, "/api/audible-import", bytes.NewBufferString(`{"asin":"B08GB58KD5"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("Origin", "http://"+req.Host)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("same-origin status = %d, body %s", rec.Code, rec.Body)
	}
}

func TestAudibleImport_CheckKeepsTheAnchor(t *testing.T) {
	store := newTestStore(t)
	store.Upsert(state.BookState{ASIN: "B08GB58KD5", Title: "Project Hail Mary: A Novel", Author: "Andy Weir", Unmatched: true})
	imp := &fakeImporter{
		fakeSearcher: fakeSearcher{results: []hardcover.SearchResult{{ID: 10, Title: "Project Hail Mary", AuthorNames: []string{"Andy Weir"}}}},
		res:          hardcover.AudibleImport{Pending: true},
	}
	srv := New(store, imp)
	rec := postImport(t, srv, `{"asin":"B08GB58KD5"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d", rec.Code)
	}
	if got := decodeJSON[audibleImportResponse](t, rec); got.HardcoverBookID != 10 {
		t.Errorf("pending response = %+v, want the anchor book 10 (subtitle on Audible's side only)", got)
	}
	if len(imp.imports) != 1 || imp.imports[0] == nil || *imp.imports[0] != 10 {
		t.Errorf("imports = %v, want anchored to 10", imp.imports)
	}
}

func TestAudibleImport_RejectsAnotherBookThanTheMatch(t *testing.T) {
	store := newTestStore(t)
	id := int64(100)
	store.Upsert(state.BookState{ASIN: "B08GB58KD5", Status: state.StatusInProgress, HardcoverBookID: &id})
	imp := &fakeImporter{res: hardcover.AudibleImport{BookID: 200, EditionID: 5}}
	rec := postImport(t, New(store, imp), `{"asin":"B08GB58KD5","hardcoverBookId":200}`)
	if rec.Code != http.StatusConflict || len(imp.imports) != 0 {
		t.Fatalf("status = %d, imports = %d; want 409 and no import", rec.Code, len(imp.imports))
	}
	// Without an id the import targets the match, 100.
	imp.res.BookID = 100
	postImport(t, New(store, imp), `{"asin":"B08GB58KD5"}`)
	if len(imp.imports) != 1 || imp.imports[0] == nil || *imp.imports[0] != 100 {
		t.Errorf("imports = %v, want one anchored to the match 100", imp.imports)
	}
}

func TestAudibleImport_UnmatchedBookTakesNoClientBook(t *testing.T) {
	store := newTestStore(t)
	store.Upsert(state.BookState{ASIN: "B08GB58KD5", Title: "Dune", Author: "Frank Herbert", Unmatched: true})
	imp := &fakeImporter{}
	if rec := postImport(t, New(store, imp), `{"asin":"B08GB58KD5","hardcoverBookId":200}`); rec.Code != http.StatusBadRequest || len(imp.imports) != 0 {
		t.Fatalf("status = %d, imports = %d; want 400 and no import", rec.Code, len(imp.imports))
	}
}

func TestAudibleImport_NoAuthorNoAutomaticBook(t *testing.T) {
	store := newTestStore(t)
	store.Upsert(state.BookState{ASIN: "B08GB58KD5", Title: "Home", Unmatched: true})
	imp := &fakeImporter{
		fakeSearcher: fakeSearcher{results: []hardcover.SearchResult{{ID: 10, Title: "Home", AuthorNames: []string{"Toni Morrison"}}}},
		res:          hardcover.AudibleImport{BookID: 11, EditionID: 55},
	}
	postImport(t, New(store, imp), `{"asin":"B08GB58KD5"}`)
	if len(imp.imports) != 1 || imp.imports[0] != nil {
		t.Errorf("imports = %v, want unanchored without an author", imp.imports)
	}
}

func TestAudibleImport_PendingCheckKeepsNoAnchor(t *testing.T) {
	store := newTestStore(t)
	store.Upsert(state.BookState{ASIN: "B08GB58KD5", Title: "Dune", Author: "Frank Herbert", Unmatched: true})
	imp := &fakeImporter{res: hardcover.AudibleImport{Pending: true}}
	srv := New(store, imp)
	if rec := postImport(t, srv, `{"asin":"B08GB58KD5"}`); rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d", rec.Code)
	}
	// A matching book shows up in search before the check.
	imp.results = []hardcover.SearchResult{{ID: 10, Title: "Dune", AuthorNames: []string{"Frank Herbert"}}}
	imp.res = hardcover.AudibleImport{BookID: 12, EditionID: 55}
	if rec := postImport(t, srv, `{"asin":"B08GB58KD5","check":true}`); rec.Code != http.StatusOK {
		t.Fatalf("check status = %d, body %s", rec.Code, rec.Body)
	}
	if len(imp.checks) != 1 || imp.checks[0] != nil {
		t.Errorf("checks = %v, want one, unanchored as the import was", imp.checks)
	}
	// Pressing Add again while pending only checks, never imports twice.
	store.Upsert(state.BookState{ASIN: "B2", Unmatched: true})
	imp.res = hardcover.AudibleImport{Pending: true}
	postImport(t, srv, `{"asin":"B2"}`)
	postImport(t, srv, `{"asin":"B2"}`)
	if len(imp.imports) != 2 {
		t.Errorf("imports = %d, want B08GB58KD5's and one for B2", len(imp.imports))
	}
}

func TestAudibleImport_AlreadyImportedDoesNotWriteAgain(t *testing.T) {
	store := newTestStore(t)
	id := int64(10)
	store.Upsert(state.BookState{ASIN: "B08GB58KD5", Status: state.StatusInProgress, HardcoverBookID: &id})
	ed := int64(55)
	store.SetEdition(state.EditionRecord{ASIN: "B08GB58KD5", BookID: 10, EditionID: &ed, Imported: true})
	imp := &fakeImporter{}
	rec := postImport(t, New(store, imp), `{"asin":"B08GB58KD5"}`)
	if rec.Code != http.StatusOK || len(imp.imports) != 0 {
		t.Fatalf("status = %d, imports = %d; want 200 without an import", rec.Code, len(imp.imports))
	}
}

func TestAudibleImport_ConcurrentRequestsImportOnce(t *testing.T) {
	store := newTestStore(t)
	store.Upsert(state.BookState{ASIN: "B08GB58KD5", Unmatched: true})
	imp := &fakeImporter{res: hardcover.AudibleImport{BookID: 10, EditionID: 55}, block: make(chan struct{}), started: make(chan struct{})}
	srv := New(store, imp)
	first := make(chan int)
	go func() { first <- postImport(t, srv, `{"asin":"B08GB58KD5"}`).Code }()
	<-imp.started
	if rec := postImport(t, srv, `{"asin":"B08GB58KD5"}`); rec.Code != http.StatusAccepted {
		t.Errorf("second request status = %d, want 202 pending while the first runs", rec.Code)
	}
	close(imp.block)
	if code := <-first; code != http.StatusOK {
		t.Errorf("first request status = %d", code)
	}
	if len(imp.imports) != 1 {
		t.Errorf("imports = %d, want 1", len(imp.imports))
	}
}

func TestAudibleImport_KeepsProgressWrittenMeanwhile(t *testing.T) {
	store := newTestStore(t)
	store.Upsert(state.BookState{ASIN: "B08GB58KD5", Title: "Dune", Status: state.StatusInProgress, PercentComplete: 30, Unmatched: true})
	imp := &fakeImporter{res: hardcover.AudibleImport{BookID: 10, EditionID: 55}, block: make(chan struct{}), started: make(chan struct{})}
	srv := New(store, imp)
	done := make(chan int)
	go func() { done <- postImport(t, srv, `{"asin":"B08GB58KD5"}`).Code }()
	<-imp.started
	store.Upsert(state.BookState{ASIN: "B08GB58KD5", Title: "Dune", Status: state.StatusInProgress, PercentComplete: 70, Unmatched: true})
	close(imp.block)
	if code := <-done; code != http.StatusOK {
		t.Fatalf("status = %d", code)
	}
	bs, _ := store.Get("B08GB58KD5")
	if bs.PercentComplete != 70 || bs.HardcoverBookID == nil || *bs.HardcoverBookID != 10 {
		t.Errorf("state = %+v, want 70%% kept and matched to 10", bs)
	}
}

func TestAudibleImport_RefusedWhileASyncRuns(t *testing.T) {
	store := newTestStore(t)
	store.Upsert(state.BookState{ASIN: "B08GB58KD5", Unmatched: true})
	imp := &fakeImporter{}
	srv := New(store, imp).WithService(&fakeService{syncing: true}, context.Background(), nil)
	if rec := postImport(t, srv, `{"asin":"B08GB58KD5"}`); rec.Code != http.StatusConflict || len(imp.imports) != 0 {
		t.Fatalf("status = %d, imports = %d; want 409 and no import", rec.Code, len(imp.imports))
	}
}

func TestAudibleImport_StrictJSON(t *testing.T) {
	store := newTestStore(t)
	store.Upsert(state.BookState{ASIN: "B08GB58KD5", Unmatched: true})
	imp := &fakeImporter{}
	srv := New(store, imp)
	for name, tc := range map[string]struct{ ct, body string }{
		"json-invalid type": {"application/json-invalid", `{"asin":"B08GB58KD5"}`},
		"trailing json":     {"application/json", `{"asin":"B08GB58KD5"}{"asin":"B2"}`},
		"too big":           {"application/json", `{"asin":"` + strings.Repeat("x", 5000) + `"}`},
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/audible-import", bytes.NewBufferString(tc.body))
		req.Header.Set("Content-Type", tc.ct)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code < 400 {
			t.Errorf("%s: status = %d, want refused", name, rec.Code)
		}
	}
	// A charset parameter is fine.
	req := httptest.NewRequest(http.MethodPost, "/api/audible-import", bytes.NewBufferString(`{"asin":"B08GB58KD5"}`))
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code >= 400 {
		t.Errorf("charset status = %d, body %s", rec.Code, rec.Body)
	}
	if len(imp.imports) != 1 {
		t.Errorf("imports = %d, want only the valid request", len(imp.imports))
	}
}

func TestAudibleImport_LandedElsewhereIsRecordedAndNotRepeated(t *testing.T) {
	store := newTestStore(t)
	store.Upsert(state.BookState{ASIN: "B0106GNI6K", Title: "Nazi Hunter: Atlantis", Author: "Jeremy Robinson", Unmatched: true})
	imp := &fakeImporter{err: &hardcover.ImportConflict{Reason: "edition 30497449 isn't an audiobook", BookID: 55, EditionID: 30497449, Slug: "i-am-cowboy"}}
	srv := New(store, imp)

	rec := postImport(t, srv, `{"asin":"B0106GNI6K"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body)
	}
	got := decodeJSON[audibleImportResponse](t, rec)
	if got.Status != "elsewhere" || got.HardcoverBookID != 55 || got.Slug != "i-am-cowboy" || got.Message == "" {
		t.Errorf("response = %+v, want where it landed", got)
	}
	bs, _ := store.Get("B0106GNI6K")
	if !bs.Unmatched {
		t.Errorf("state = %+v, want still unmatched", bs)
	}

	// A second press only looks; it doesn't import again.
	rec = postImport(t, srv, `{"asin":"B0106GNI6K"}`)
	got = decodeJSON[audibleImportResponse](t, rec)
	if rec.Code != http.StatusOK || got.Status != "elsewhere" || got.Slug != "i-am-cowboy" {
		t.Errorf("second press = %d %+v", rec.Code, got)
	}
	if len(imp.imports) != 1 || imp.looks != 1 {
		t.Errorf("imports = %d, looks = %d; want 1 import and 1 read-only look", len(imp.imports), imp.looks)
	}

	// Once Hardcover has the audiobook, the next press matches it.
	imp.audible = &hardcover.AudibleImport{Status: "loaded", BookID: 77, EditionID: 88, Slug: "nazi-hunter-atlantis", Linked: true}
	rec = postImport(t, srv, `{"asin":"B0106GNI6K"}`)
	got = decodeJSON[audibleImportResponse](t, rec)
	if got.Status != "added" || got.HardcoverBookID != 77 || len(imp.imports) != 1 {
		t.Errorf("after the fix = %+v, imports %d", got, len(imp.imports))
	}
	if c, _ := store.ImportConflictFor("B0106GNI6K"); c != nil {
		t.Errorf("conflict = %+v, want cleared once matched", c)
	}
}

func TestAudibleImport_SlowImportAnswersPendingThenCheckCollectsIt(t *testing.T) {
	// A proxy in front of the app would time out a long import. The
	// request answers pending, the import carries on, and a check returns
	// its outcome without importing again.
	old := importJobWait
	importJobWait = 50 * time.Millisecond
	t.Cleanup(func() { importJobWait = old })
	store := newTestStore(t)
	store.Upsert(state.BookState{ASIN: "B08GB58KD5", Title: "Dune", Unmatched: true})
	imp := &fakeImporter{res: hardcover.AudibleImport{Status: "created", BookID: 10, EditionID: 55, Slug: "dune", Linked: true}, block: make(chan struct{}), started: make(chan struct{})}
	srv := New(store, imp)

	rec := postImport(t, srv, `{"asin":"B08GB58KD5"}`)
	if got := decodeJSON[audibleImportResponse](t, rec); rec.Code != http.StatusAccepted || got.Status != "pending" {
		t.Fatalf("slow import = %d %+v, want 202 pending", rec.Code, got)
	}
	close(imp.block)
	var got audibleImportResponse
	for i := 0; i < 50; i++ {
		rec = postImport(t, srv, `{"asin":"B08GB58KD5","check":true}`)
		if got = decodeJSON[audibleImportResponse](t, rec); got.Status != "pending" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if rec.Code != http.StatusOK || got.Status != "added" || got.HardcoverBookID != 10 {
		t.Errorf("check = %d %s, want the import's outcome", rec.Code, rec.Body)
	}
	if len(imp.imports) != 1 {
		t.Errorf("imports = %d, want 1", len(imp.imports))
	}
}

func TestAudibleImport_QueuedImportKeepsItsTarget(t *testing.T) {
	// Asked for while the book was unmatched; by its turn the user matched
	// it to another book. The import must not silently anchor there.
	store := newTestStore(t)
	store.Upsert(state.BookState{ASIN: "B08GB58KD5", Title: "Dune", Author: "Frank Herbert", Unmatched: true})
	imp := &fakeImporter{res: hardcover.AudibleImport{BookID: 10, EditionID: 55}}
	gate := make(chan struct{})
	svc := &fakeService{exclusiveGate: gate}
	srv := New(store, imp).WithService(svc, context.Background(), nil)
	old := importJobWait
	importJobWait = 20 * time.Millisecond
	t.Cleanup(func() { importJobWait = old })

	rec := postImport(t, srv, `{"asin":"B08GB58KD5"}`)
	got := decodeJSON[audibleImportResponse](t, rec)
	if got.Status != "pending" || got.OperationID == "" {
		t.Fatalf("first answer = %+v, want pending with an operation id", got)
	}
	matched := int64(99)
	store.Upsert(state.BookState{ASIN: "B08GB58KD5", HardcoverBookID: &matched})
	close(gate)
	var rec2 *httptest.ResponseRecorder
	for i := 0; i < 50; i++ {
		rec2 = postImport(t, srv, `{"asin":"B08GB58KD5","check":true,"operationId":"`+got.OperationID+`"}`)
		if rec2.Code != http.StatusAccepted {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if rec2.Code != http.StatusConflict || len(imp.imports) != 0 {
		t.Errorf("outcome = %d %s, imports %d; want 409 and no import", rec2.Code, rec2.Body, len(imp.imports))
	}
}

func TestAudibleImport_FailedConfirmationStaysPendingAndChecks(t *testing.T) {
	// The mutation went out but its verification failed: the import stays
	// pending, so the next press only checks and never imports again.
	store := newTestStore(t)
	store.Upsert(state.BookState{ASIN: "B08GB58KD5", Title: "Dune", Unmatched: true})
	imp := &fakeImporter{err: errors.New("connection reset")}
	srv := New(store, imp)
	if rec := postImport(t, srv, `{"asin":"B08GB58KD5"}`); rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d %s, want 502", rec.Code, rec.Body)
	}
	if p, _ := store.PendingImport("B08GB58KD5"); p == nil {
		t.Fatal("pending import = nil, want it kept for a check")
	}
	imp.err = nil
	imp.res = hardcover.AudibleImport{Status: "created", BookID: 10, EditionID: 55, Linked: true}
	rec := postImport(t, srv, `{"asin":"B08GB58KD5"}`)
	if got := decodeJSON[audibleImportResponse](t, rec); got.Status != "added" {
		t.Fatalf("second press = %d %+v", rec.Code, got)
	}
	if len(imp.imports) != 1 || len(imp.checks) != 1 {
		t.Errorf("imports = %d, checks = %d; want 1 import then 1 check", len(imp.imports), len(imp.checks))
	}
}

func TestAudibleImport_LongPendingWithNothingOnHardcoverLetsYouStartOver(t *testing.T) {
	store := newTestStore(t)
	store.Upsert(state.BookState{ASIN: "B08GB58KD5", Title: "Dune", Unmatched: true})
	store.SetPendingImport("B08GB58KD5", nil)
	old := pendingReconcileAge
	pendingReconcileAge = -time.Second
	t.Cleanup(func() { pendingReconcileAge = old })
	imp := &fakeImporter{res: hardcover.AudibleImport{Pending: true}}
	srv := New(store, imp)
	rec := postImport(t, srv, `{"asin":"B08GB58KD5","check":true}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "press Add to try again") {
		t.Fatalf("check = %d %s, want a 409 that lets you start over", rec.Code, rec.Body)
	}
	if p, _ := store.PendingImport("B08GB58KD5"); p != nil {
		t.Errorf("pending = %+v, want cleared", p)
	}
	if imp.looks != 1 || len(imp.imports) != 0 {
		t.Errorf("looks = %d, imports = %d; want one read-only look and no import", imp.looks, len(imp.imports))
	}
}

func TestAudibleImport_OutcomeGoesToItsOwnOperation(t *testing.T) {
	old := importJobWait
	importJobWait = 20 * time.Millisecond
	t.Cleanup(func() { importJobWait = old })
	store := newTestStore(t)
	store.Upsert(state.BookState{ASIN: "B08GB58KD5", Title: "Dune", Unmatched: true})
	imp := &fakeImporter{res: hardcover.AudibleImport{Status: "created", BookID: 10, EditionID: 55}, block: make(chan struct{}), started: make(chan struct{})}
	srv := New(store, imp)
	got := decodeJSON[audibleImportResponse](t, postImport(t, srv, `{"asin":"B08GB58KD5"}`))
	close(imp.block)
	time.Sleep(50 * time.Millisecond)
	if rec := postImport(t, srv, `{"asin":"B08GB58KD5","check":true,"operationId":"someone-else"}`); rec.Code == http.StatusOK {
		t.Errorf("another operation's check = %d %s, want not this outcome", rec.Code, rec.Body)
	}
	rec := postImport(t, srv, `{"asin":"B08GB58KD5","check":true,"operationId":"`+got.OperationID+`"}`)
	if out := decodeJSON[audibleImportResponse](t, rec); out.Status != "added" {
		t.Errorf("own check = %d %+v, want the outcome", rec.Code, out)
	}
}

func TestAudibleImport_AbandonedOutcomeExpires(t *testing.T) {
	old, oldTTL := importJobWait, importOutcomeTTL
	importJobWait, importOutcomeTTL = 10*time.Millisecond, 30*time.Millisecond
	t.Cleanup(func() { importJobWait, importOutcomeTTL = old, oldTTL })
	store := newTestStore(t)
	store.Upsert(state.BookState{ASIN: "B08GB58KD5", Title: "Dune", Unmatched: true})
	imp := &fakeImporter{res: hardcover.AudibleImport{Status: "created", BookID: 10, EditionID: 55}, block: make(chan struct{}), started: make(chan struct{})}
	srv := New(store, imp)
	postImport(t, srv, `{"asin":"B08GB58KD5"}`)
	close(imp.block)
	time.Sleep(150 * time.Millisecond)
	if _, ok := srv.importJobs.Load("B08GB58KD5"); ok {
		t.Error("finished outcome still held after its TTL, want it dropped")
	}
}

func TestBookOps_MatchAndNotWantedWaitForAnImport(t *testing.T) {
	store := newTestStore(t)
	store.Upsert(state.BookState{ASIN: "B08GB58KD5", Title: "Dune", Unmatched: true})
	imp := &fakeImporter{res: hardcover.AudibleImport{BookID: 10, EditionID: 55}, block: make(chan struct{}), started: make(chan struct{})}
	srv := New(store, imp)
	old := importJobWait
	importJobWait = 10 * time.Millisecond
	t.Cleanup(func() { importJobWait = old })
	first := postImport(t, srv, `{"asin":"B08GB58KD5"}`)
	select {
	case <-imp.started:
	case <-time.After(2 * time.Second):
		t.Fatalf("import never started: %d %s", first.Code, first.Body)
	}
	defer close(imp.block)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/resolve", strings.NewReader(`{"asin":"B08GB58KD5","hardcoverBookId":99}`))
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Errorf("match during an import = %d, want 409", rec.Code)
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/editions/B08GB58KD5/dismiss", nil)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Errorf("dismiss during an import = %d, want 409", rec.Code)
	}
}

func TestBookOps_NotWantedWaitsForAnImport(t *testing.T) {
	store := newTestStore(t)
	srv := New(store, &fakeImporter{}).WithService(&fakeService{}, context.Background(), nil)
	release, busy := srv.claimBook("B08GB58KD5", "import")
	if busy != "" {
		t.Fatal(busy)
	}
	defer release()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/api/review/decision", strings.NewReader(`{"asins":["B08GB58KD5"],"decision":"not_wanted"}`))
	req.Header.Set("Content-Type", "application/json")
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Errorf("Not wanted during an import = %d %s, want 409", rec.Code, rec.Body)
	}
}
