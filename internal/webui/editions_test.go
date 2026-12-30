package webui

import (
	"bytes"
	"context"

	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/kbuechl/audible-hardcover-sync/internal/hardcover"
	"github.com/kbuechl/audible-hardcover-sync/internal/state"
)

type fakeImporter struct {
	fakeSearcher
	res     hardcover.AudibleImport
	err     error
	imports []*int64
	checks  int
}

func (f *fakeImporter) ImportAudible(ctx context.Context, asin string, bookID *int64) (hardcover.AudibleImport, error) {
	f.imports = append(f.imports, bookID)
	return f.res, f.err
}

func (f *fakeImporter) CheckAudibleImport(ctx context.Context, asin string, bookID *int64) (hardcover.AudibleImport, error) {
	f.checks++
	return f.res, f.err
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
	imp := &fakeImporter{res: hardcover.AudibleImport{BookID: 10, EditionID: 55}}
	if rec := postImport(t, New(store, imp), `{"asin":"B08GB58KD5","check":true}`); rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if imp.checks != 1 || len(imp.imports) != 0 {
		t.Errorf("checks = %d, imports = %d; want a check only", imp.checks, len(imp.imports))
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
	if ed, _ := store.Edition("B08GB58KD5"); ed == nil || ed.ASINLinked || !ed.Dismissed {
		t.Errorf("edition record = %+v, want not linked, and off the Editions page", ed)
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
