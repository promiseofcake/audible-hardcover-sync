package state

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
)

func TestEditions_MissingAudioListsOnlyCurrentUnlinkedMatches(t *testing.T) {
	s := openTestStore(t)
	book := func(asin string, id int64) {
		if err := s.Upsert(BookState{ASIN: asin, Status: StatusInProgress, HardcoverBookID: &id}); err != nil {
			t.Fatal(err)
		}
	}
	book("A1", 1)
	book("A2", 2)
	book("A3", 30) // re-matched by hand since the record
	for _, r := range []EditionRecord{
		{ASIN: "A1", BookID: 1, Title: "Unlinked"},
		{ASIN: "A2", BookID: 2, ASINLinked: true, Audiobook: true, Title: "Linked"},
		{ASIN: "A3", BookID: 3, Title: "Stale"},
	} {
		if err := s.SetEdition(r); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.ListMissingAudio()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ASIN != "A1" || got[0].Title != "Unlinked" {
		t.Fatalf("ListMissingAudio() = %+v, want only A1", got)
	}

	if err := s.DismissEdition("A1"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.ListMissingAudio(); len(got) != 0 {
		t.Fatalf("after dismiss ListMissingAudio() = %+v, want none", got)
	}
	// The same book again keeps the dismissal and the title.
	if err := s.SetEdition(EditionRecord{ASIN: "A1", BookID: 1}); err != nil {
		t.Fatal(err)
	}
	r, _ := s.Edition("A1")
	if r == nil || !r.Dismissed || r.Title != "Unlinked" {
		t.Fatalf("Edition(A1) = %+v, want dismissed with title kept", r)
	}
	// Another book clears it.
	if err := s.SetEdition(EditionRecord{ASIN: "A1", BookID: 9}); err != nil {
		t.Fatal(err)
	}
	if r, _ := s.Edition("A1"); r == nil || r.Dismissed {
		t.Fatalf("Edition(A1) = %+v, want not dismissed after a new match", r)
	}
}

func TestEditions_ForgetAndReset(t *testing.T) {
	s := openTestStore(t)
	id := int64(1)
	s.Upsert(BookState{ASIN: "A1", Status: StatusInProgress, HardcoverBookID: &id})
	s.SetEdition(EditionRecord{ASIN: "A1", BookID: 1})
	s.SetEdition(EditionRecord{ASIN: "A2", BookID: 2})
	if err := s.Forget("A1"); err != nil {
		t.Fatal(err)
	}
	if r, _ := s.Edition("A1"); r != nil {
		t.Errorf("Edition(A1) after Forget = %+v, want nil", r)
	}
	if err := s.ResetSync(); err != nil {
		t.Fatal(err)
	}
	if r, _ := s.Edition("A2"); r != nil {
		t.Errorf("Edition(A2) after ResetSync = %+v, want nil", r)
	}
}

func TestMatchImported_KeepsNewerProgressAndChecksTheMatch(t *testing.T) {
	s := openTestStore(t)
	if err := s.Upsert(BookState{ASIN: "A1", Title: "Dune", Status: StatusInProgress, PercentComplete: 30, Unmatched: true}); err != nil {
		t.Fatal(err)
	}
	// A sync records more progress while the import runs.
	if err := s.Upsert(BookState{ASIN: "A1", Title: "Dune", Status: StatusInProgress, PercentComplete: 70, Unmatched: true}); err != nil {
		t.Fatal(err)
	}
	s.SetPendingImport("A1", nil)
	ed := int64(55)
	if err := s.MatchImported("A1", nil, 10, true, EditionRecord{EditionID: &ed, Audiobook: true, ASINLinked: true, Imported: true}); err != nil {
		t.Fatalf("MatchImported() = %v", err)
	}
	bs, _ := s.Get("A1")
	if bs.PercentComplete != 70 || bs.Unmatched || bs.HardcoverBookID == nil || *bs.HardcoverBookID != 10 || bs.Status != "" || bs.Title != "Dune" {
		t.Errorf("state = %+v, want 70%% kept, title kept, matched to 10 with status cleared", bs)
	}
	if rec, _ := s.Edition("A1"); rec == nil || !rec.Imported || rec.BookID != 10 {
		t.Errorf("edition = %+v, want imported on book 10", rec)
	}
	if p, _ := s.PendingImport("A1"); p != nil {
		t.Errorf("pending = %+v, want cleared", p)
	}

	// The book was matched by hand to 20 since: a stale import is refused.
	twenty := int64(20)
	s.Upsert(BookState{ASIN: "A2", Status: StatusInProgress, HardcoverBookID: &twenty})
	if err := s.MatchImported("A2", nil, 10, true, EditionRecord{}); !errors.Is(err, ErrMatchChanged) {
		t.Errorf("MatchImported() = %v, want ErrMatchChanged", err)
	}
	if rec, _ := s.Edition("A2"); rec != nil {
		t.Errorf("edition = %+v, want nothing saved", rec)
	}
}

func TestPendingImportRoundTrip(t *testing.T) {
	s := openTestStore(t)
	if p, _ := s.PendingImport("A1"); p != nil {
		t.Fatalf("pending = %+v before any", p)
	}
	s.SetPendingImport("A1", nil)
	if p, _ := s.PendingImport("A1"); p == nil || p.BookID != nil {
		t.Fatalf("pending = %+v, want unanchored", p)
	}
	ten := int64(10)
	s.SetPendingImport("A2", &ten)
	if p, _ := s.PendingImport("A2"); p == nil || p.BookID == nil || *p.BookID != 10 {
		t.Fatalf("pending = %+v, want anchored to 10", p)
	}
	s.ClearPendingImport("A2")
	if p, _ := s.PendingImport("A2"); p != nil {
		t.Errorf("pending = %+v, want cleared", p)
	}
}

func TestImportedIsSeparateFromDismissed(t *testing.T) {
	s := openTestStore(t)
	id := int64(1)
	s.Upsert(BookState{ASIN: "A1", Status: StatusInProgress, HardcoverBookID: &id})
	s.SetEdition(EditionRecord{ASIN: "A1", BookID: 1, Imported: true})
	if got, _ := s.ListMissingAudio(); len(got) != 0 {
		t.Errorf("ListMissingAudio() = %+v, want imported books left out", got)
	}
	rec, _ := s.Edition("A1")
	if rec.Dismissed || !rec.Imported {
		t.Errorf("record = %+v, want imported and not dismissed", rec)
	}
}

func TestOpen_AddsImportedToAnEarlierEditionsTable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	// book_editions as the first test image of this feature created it.
	if _, err := db.Exec(`CREATE TABLE book_editions (
		asin TEXT PRIMARY KEY, book_id INTEGER NOT NULL, edition_id INTEGER,
		audiobook INTEGER NOT NULL DEFAULT 0, asin_linked INTEGER NOT NULL DEFAULT 0,
		slug TEXT NOT NULL DEFAULT '', title TEXT NOT NULL DEFAULT '', author TEXT NOT NULL DEFAULT '',
		cover_url TEXT NOT NULL DEFAULT '', dismissed INTEGER NOT NULL DEFAULT 0, updated_at TEXT NOT NULL);
		INSERT INTO book_editions (asin, book_id, updated_at) VALUES ('A1', 1, '2026-12-30T00:00:00Z');`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open() = %v", err)
	}
	defer s.Close()
	if rec, err := s.Edition("A1"); err != nil || rec == nil || rec.Imported {
		t.Errorf("Edition(A1) = %+v, %v; want the old row, not imported", rec, err)
	}
}
