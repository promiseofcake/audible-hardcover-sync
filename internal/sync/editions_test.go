package sync

import (
	"context"
	"slices"
	"testing"

	"github.com/kbuechl/audible-hardcover-sync/internal/audible"
	"github.com/kbuechl/audible-hardcover-sync/internal/hardcover"
	"github.com/kbuechl/audible-hardcover-sync/internal/state"
)

func runEditions(t *testing.T, fh *fakeHardcover, store *state.Store, items ...audible.LibraryItem) Result {
	t.Helper()
	res, err := Run(context.Background(), Deps{
		Audible: &fakeAudible{items: items}, Hardcover: fh, Store: store,
		Notifier: &fakeNotifier{}, MatchConfidence: 0.95,
	})
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	return res
}

func TestRun_FuzzySearchesTitleAndAuthorFirst(t *testing.T) {
	fh := newFakeHardcover()
	fh.searchResults["Dune Frank Herbert"] = []hardcover.SearchResult{
		{ID: 10, Title: "Dune", AuthorNames: []string{"Frank Herbert"}, Slug: "dune"},
	}
	fh.audioEditionByBook[10] = 101
	store := newTestStore(t)

	res := runEditions(t, fh, store, audible.LibraryItem{ASIN: "B1", Title: "Dune", Author: "Frank Herbert", PercentComplete: 40})
	if res.Synced != 1 {
		t.Fatalf("Synced = %d, want 1", res.Synced)
	}
	if !slices.Equal(fh.searched, []string{"Dune Frank Herbert"}) {
		t.Errorf("searched = %q, want only the title and author", fh.searched)
	}
	if got := fh.inserted[10]; got.editionID == nil || *got.editionID != 101 {
		t.Errorf("inserted edition = %v, want the default audiobook edition 101", got.editionID)
	}
	rec, _ := store.Edition("B1")
	if rec == nil || rec.BookID != 10 || rec.ASINLinked || !rec.Audiobook || rec.Slug != "dune" || rec.Title != "Dune" {
		t.Errorf("edition record = %+v, want book 10, audiobook not linked to the ASIN", rec)
	}
}

func TestRun_FuzzyFallsBackToTitleOnly(t *testing.T) {
	fh := newFakeHardcover()
	fh.searchResults["Dune"] = []hardcover.SearchResult{{ID: 10, Title: "Dune", AuthorNames: []string{"Frank Herbert"}}}
	store := newTestStore(t)

	res := runEditions(t, fh, store, audible.LibraryItem{ASIN: "B1", Title: "Dune", Author: "Frank Herbert", PercentComplete: 40})
	if res.Synced != 1 {
		t.Fatalf("Synced = %d, want 1", res.Synced)
	}
	if !slices.Equal(fh.searched, []string{"Dune Frank Herbert", "Dune"}) {
		t.Errorf("searched = %q, want title and author, then title", fh.searched)
	}
}

func TestRun_ASINMatchIsRecordedLinked(t *testing.T) {
	fh := newFakeHardcover()
	fh.byASIN = map[string]int64{"B1": 20}
	store := newTestStore(t)

	runEditions(t, fh, store, audible.LibraryItem{ASIN: "B1", Title: "X", PercentComplete: 40})
	rec, _ := store.Edition("B1")
	if rec == nil || rec.BookID != 20 || !rec.ASINLinked {
		t.Errorf("edition record = %+v, want book 20 linked to the ASIN", rec)
	}
	if got, _ := store.ListMissingAudio(); len(got) != 0 {
		t.Errorf("ListMissingAudio() = %+v, want none for a linked book", got)
	}
}

func TestRun_CachedMatchLooksUpEditionOnce(t *testing.T) {
	fh := newFakeHardcover()
	fh.audioEditionByBook[30] = 301
	store := newTestStore(t)
	// Matched by hand before editions were recorded.
	id := int64(30)
	if err := store.Upsert(state.BookState{ASIN: "B1", HardcoverBookID: &id}); err != nil {
		t.Fatal(err)
	}
	item := audible.LibraryItem{ASIN: "B1", Title: "Hand matched", PercentComplete: 10}

	runEditions(t, fh, store, item)
	if got := fh.inserted[30]; got.editionID == nil || *got.editionID != 301 {
		t.Errorf("inserted edition = %v, want 301 from the book's defaults", got.editionID)
	}
	rec, _ := store.Edition("B1")
	if rec == nil || rec.BookID != 30 || rec.ASINLinked {
		t.Fatalf("edition record = %+v, want book 30, not linked", rec)
	}
	if missing, _ := store.ListMissingAudio(); len(missing) != 1 {
		t.Errorf("ListMissingAudio() = %+v, want the hand-matched book", missing)
	}

	lookups := fh.identifierLookups
	item.PercentComplete = 20
	runEditions(t, fh, store, item)
	if fh.identifierLookups != lookups {
		t.Errorf("identifier lookups went from %d to %d, want the recorded edition reused", lookups, fh.identifierLookups)
	}
}
