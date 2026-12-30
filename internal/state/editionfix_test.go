package state

import (
	"testing"
	"time"
)

func TestEditionFixes_QueueRunFinish(t *testing.T) {
	s := openTestStore(t)
	from := int64(11)
	n, err := s.QueueEditionFixes([]EditionFix{
		{ASIN: "A1", UserBookID: 50, FromEditionID: &from, ToEditionID: 99, Created: true},
		{ASIN: "A2", UserBookID: 51, ToEditionID: 98},
	})
	if err != nil || n != 2 {
		t.Fatalf("QueueEditionFixes = %d, %v", n, err)
	}
	// A waiting fix isn't queued twice.
	if n, _ := s.QueueEditionFixes([]EditionFix{{ASIN: "A1", UserBookID: 50, ToEditionID: 99}}); n != 0 {
		t.Errorf("queued again = %d, want 0", n)
	}
	f, err := s.NextEditionFix()
	if err != nil || f == nil || f.ASIN != "A1" || f.Status != FixRunning || f.FromEditionID == nil || *f.FromEditionID != 11 || !f.Created {
		t.Fatalf("NextEditionFix = %+v, %v", f, err)
	}
	if err := s.FinishEditionFix("A1", FixDone, "Moved", []int64{7, 8}); err != nil {
		t.Fatal(err)
	}
	got, _ := s.EditionFixFor("A1")
	if got.Status != FixDone || len(got.MovedReadIDs) != 2 || got.MovedReadIDs[1] != 8 {
		t.Errorf("A1 = %+v", got)
	}
	if n, _ := s.CancelEditionFixes(); n != 1 {
		t.Errorf("CancelEditionFixes = %d, want A2 dropped", n)
	}
	if err := s.ClearFinishedEditionFixes(); err != nil {
		t.Fatal(err)
	}
	if list, _ := s.EditionFixes(); len(list) != 1 {
		t.Errorf("fixes = %+v, want the moved book kept for Put back", list)
	}
}

func TestEditionFixes_RequeueRunning(t *testing.T) {
	s := openTestStore(t)
	s.QueueEditionFixes([]EditionFix{{ASIN: "A1", UserBookID: 50, ToEditionID: 99}})
	s.NextEditionFix()
	if n, err := s.RequeueRunningEditionFixes(); err != nil || n != 1 {
		t.Errorf("RequeueRunningEditionFixes = %d, %v", n, err)
	}
	if f, _ := s.NextEditionFix(); f == nil {
		t.Error("fix not queued again")
	}
}

func TestEditionFixCandidates(t *testing.T) {
	s := openTestStore(t)
	add := func(asin string, bookID int64, linked bool) {
		s.Upsert(BookState{ASIN: asin, Title: asin, Status: StatusFinished, HardcoverBookID: &bookID})
		ed := bookID * 10
		s.SetEdition(EditionRecord{ASIN: asin, BookID: bookID, EditionID: &ed, Audiobook: true, ASINLinked: linked})
	}
	add("A1", 1, true)
	add("A2", 2, true)
	add("A3", 3, false) // audiobook not linked to the ASIN: left out
	s.RecordAction(SyncAction{ASIN: "A1", Kind: ActionInserted, UserBookID: 100, At: time.Now()})
	s.SeeReviewBook(ReviewBook{ASIN: "A2"})
	s.SetDecision([]string{"A2"}, DecisionNotWanted)
	c, err := s.EditionFixCandidates()
	if err != nil || len(c) != 2 {
		t.Fatalf("EditionFixCandidates = %+v, %v; want A1 and A2", c, err)
	}
	if !c[0].Created || c[0].EditionID != 10 || c[0].NotWanted {
		t.Errorf("A1 = %+v, want created, edition 10", c[0])
	}
	if c[1].Created || !c[1].NotWanted {
		t.Errorf("A2 = %+v, want own entry, Not wanted", c[1])
	}
}
