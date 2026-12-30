package sync

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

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

func TestRun_TitleOnlySearchAfterLowConfidenceResults(t *testing.T) {
	fh := newFakeHardcover()
	fh.searchResults["Dune Frank Herbert"] = []hardcover.SearchResult{{ID: 10, Title: "Dune Messiah", AuthorNames: []string{"Frank Herbert"}}}
	fh.searchResults["Dune"] = []hardcover.SearchResult{{ID: 11, Title: "Dune", AuthorNames: []string{"Frank Herbert"}}}
	res := runEditions(t, fh, newTestStore(t), audible.LibraryItem{ASIN: "B1", Title: "Dune", Author: "Frank Herbert", PercentComplete: 40})
	if res.Synced != 1 || !slices.Equal(fh.searched, []string{"Dune Frank Herbert", "Dune"}) {
		t.Errorf("synced = %d, searched = %q; want a title-only search that matches", res.Synced, fh.searched)
	}
	if _, ok := fh.inserted[11]; !ok {
		t.Errorf("inserted = %v, want book 11", fh.inserted)
	}
}

func TestRun_FailedEditionLookupIsRetried(t *testing.T) {
	fh := newFakeHardcover()
	fh.searchResults["Dune Frank Herbert"] = []hardcover.SearchResult{{ID: 10, Title: "Dune", AuthorNames: []string{"Frank Herbert"}}}
	fh.audioEditionByBook[10] = 101
	fh.defaultEditionErr = errors.New("hardcover blipped")
	store := newTestStore(t)
	item := audible.LibraryItem{ASIN: "B1", Title: "Dune", Author: "Frank Herbert", PercentComplete: 40}

	runEditions(t, fh, store, item)
	if rec, _ := store.Edition("B1"); rec != nil {
		t.Fatalf("edition record = %+v, want none after a failed lookup", rec)
	}
	if missing, _ := store.ListMissingAudio(); len(missing) != 0 {
		t.Fatalf("missing = %+v, want none while the edition is unknown", missing)
	}

	fh.defaultEditionErr = nil
	item.PercentComplete = 50
	runEditions(t, fh, store, item)
	rec, _ := store.Edition("B1")
	if rec == nil || rec.EditionID == nil || *rec.EditionID != 101 || !rec.Audiobook {
		t.Errorf("edition record = %+v, want audiobook 101 once the lookup works", rec)
	}
}

func TestRun_OldUnlinkedRecordIsRefreshed(t *testing.T) {
	fh := newFakeHardcover()
	fh.byASIN = map[string]int64{"B1": 30} // Hardcover has linked the ASIN since
	store := newTestStore(t)
	id := int64(30)
	store.Upsert(state.BookState{ASIN: "B1", Status: state.StatusFinished, PercentComplete: 100, HardcoverBookID: &id})
	store.SetEdition(state.EditionRecord{ASIN: "B1", BookID: 30, Title: "Old"})
	store.AgeEditionForTest("B1", 8*24*time.Hour)

	runEditions(t, fh, store, audible.LibraryItem{ASIN: "B1", Title: "Old", IsFinished: true, PercentComplete: 100})
	if rec, _ := store.Edition("B1"); rec == nil || !rec.ASINLinked {
		t.Errorf("edition record = %+v, want linked after the refresh", rec)
	}
	if missing, _ := store.ListMissingAudio(); len(missing) != 0 {
		t.Errorf("missing = %+v, want the book gone from Editions", missing)
	}
}

func TestRun_BackfillsEditionsOfUnchangedBooks(t *testing.T) {
	fh := newFakeHardcover()
	store := newTestStore(t)
	var items []audible.LibraryItem
	for i := range maxEditionLookups + 5 {
		id := int64(100 + i)
		asin := fmt.Sprintf("B%09d", i)
		if err := store.Upsert(state.BookState{ASIN: asin, Status: state.StatusFinished, PercentComplete: 100, HardcoverBookID: &id}); err != nil {
			t.Fatal(err)
		}
		items = append(items, audible.LibraryItem{ASIN: asin, Title: "Book", IsFinished: true, PercentComplete: 100})
	}

	res := runEditions(t, fh, store, items...)
	if res.Unchanged != len(items) {
		t.Fatalf("Unchanged = %d, want %d", res.Unchanged, len(items))
	}
	recorded := 0
	for _, it := range items {
		if rec, _ := store.Edition(it.ASIN); rec != nil {
			recorded++
		}
	}
	if recorded != maxEditionLookups {
		t.Errorf("recorded = %d, want the first %d", recorded, maxEditionLookups)
	}
	runEditions(t, fh, store, items...)
	recorded = 0
	for _, it := range items {
		if rec, _ := store.Edition(it.ASIN); rec != nil {
			recorded++
		}
	}
	if recorded != len(items) {
		t.Errorf("after a second sync recorded = %d, want all %d", recorded, len(items))
	}
}

func TestRun_PromotionUsesLinkedAudiobookEdition(t *testing.T) {
	fh := newFakeHardcover()
	fh.byASIN = map[string]int64{"A1": 777}
	fh.audioEdition[777] = 42 // the book's default audiobook
	fh.userBooks[777] = hardcover.UserBook{ID: 200, BookID: 777, StatusID: hardcover.StatusWantToRead, EditionID: int64Ptr(7)}
	store := newTestStore(t)
	// The ASIN is linked to another audiobook edition, 55.
	if err := store.SetEdition(state.EditionRecord{ASIN: "A1", BookID: 777, EditionID: int64Ptr(55), Audiobook: true, ASINLinked: true}); err != nil {
		t.Fatal(err)
	}
	id := int64(777)
	store.Upsert(state.BookState{ASIN: "A1", Status: state.StatusNotStarted, HardcoverBookID: &id})

	runEditions(t, fh, store, audible.LibraryItem{ASIN: "A1", Title: "X", PercentComplete: 30})
	call, moved := fh.statusUpdates[200]
	if !moved || call.editionID == nil || *call.editionID != 55 {
		t.Errorf("status update = %+v (moved %v), want a switch to the linked edition 55", call, moved)
	}
}

func TestRun_RefreshKeepsAnImportedEdition(t *testing.T) {
	// The user imported audiobook edition 123, which Hardcover hasn't
	// linked to the ASIN. A week later the refresh finds only the book's
	// default audiobook 777, which is weaker evidence: 123 stays.
	fh := newFakeHardcover()
	fh.audioEditionByBook[30] = 777
	store := newTestStore(t)
	id, ed := int64(30), int64(123)
	store.Upsert(state.BookState{ASIN: "B1", Status: state.StatusFinished, PercentComplete: 100, HardcoverBookID: &id})
	store.SetEdition(state.EditionRecord{ASIN: "B1", BookID: 30, EditionID: &ed, Audiobook: true, Imported: true, Title: "Old"})
	store.AgeEditionForTest("B1", 8*24*time.Hour)

	runEditions(t, fh, store, audible.LibraryItem{ASIN: "B1", Title: "Old", IsFinished: true, PercentComplete: 100})
	rec, _ := store.Edition("B1")
	if rec == nil || rec.EditionID == nil || *rec.EditionID != 123 || !rec.Imported {
		t.Errorf("edition record = %+v, want imported edition 123 kept", rec)
	}
	if time.Since(rec.UpdatedAt) > time.Hour {
		t.Errorf("updated_at = %v, want refreshed so it isn't looked up every sync", rec.UpdatedAt)
	}
}
