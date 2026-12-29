package state

import "testing"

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
