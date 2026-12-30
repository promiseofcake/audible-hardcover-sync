package state

import (
	"path/filepath"
	"testing"
	"time"
)

func TestImportQueue_Order(t *testing.T) {
	s := openTestStore(t)
	for _, asin := range []string{"A1", "A2", "A3"} {
		if added, err := s.EnqueueImport(ImportItem{ASIN: asin, Title: asin}); err != nil || !added {
			t.Fatalf("EnqueueImport(%s) = %v, %v", asin, added, err)
		}
		time.Sleep(time.Millisecond)
	}
	// Queuing a waiting book again keeps its place.
	if added, err := s.EnqueueImport(ImportItem{ASIN: "A1"}); err != nil || added {
		t.Fatalf("EnqueueImport(A1 again) = %v, %v; want kept", added, err)
	}
	var got []string
	for {
		it, err := s.NextImport(time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if it == nil {
			break
		}
		if it.Status != ImportRunning || it.Attempts != 1 {
			t.Errorf("NextImport = %+v, want running, attempt 1", it)
		}
		got = append(got, it.ASIN)
		it.Status = ImportDone
		if err := s.FinishImport(*it); err != nil {
			t.Fatal(err)
		}
	}
	if len(got) != 3 || got[0] != "A1" || got[1] != "A2" || got[2] != "A3" {
		t.Errorf("order = %v, want A1 A2 A3", got)
	}
	// A finished book can be queued again.
	if added, err := s.EnqueueImport(ImportItem{ASIN: "A2"}); err != nil || !added {
		t.Errorf("EnqueueImport(finished A2) = %v, %v; want added", added, err)
	}
	if it, _ := s.QueuedImport("A2"); it == nil || it.Status != ImportQueued || it.Attempts != 0 {
		t.Errorf("A2 = %+v, want queued afresh", it)
	}
}

func TestImportQueue_RetryWaitsItsTurn(t *testing.T) {
	s := openTestStore(t)
	if _, err := s.EnqueueImport(ImportItem{ASIN: "A1"}); err != nil {
		t.Fatal(err)
	}
	it, _ := s.NextImport(time.Now())
	later := time.Now().Add(time.Minute)
	if err := s.RetryImport(it.ASIN, later, "Hardcover is still fetching it", false); err != nil {
		t.Fatal(err)
	}
	if next, _ := s.NextImport(time.Now()); next != nil {
		t.Errorf("NextImport before it's due = %+v, want nil", next)
	}
	if at, ok, err := s.NextImportDue(); err != nil || !ok || at.Sub(later).Abs() > time.Millisecond {
		t.Errorf("NextImportDue = %v, %v, %v; want %v", at, ok, err, later)
	}
	next, _ := s.NextImport(later.Add(time.Second))
	if next == nil || next.Attempts != 2 || next.Message != "Hardcover is still fetching it" {
		t.Errorf("NextImport when due = %+v, want attempt 2 with its message", next)
	}
}

func TestImportQueue_SurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	bookID := int64(7)
	for _, asin := range []string{"A1", "A2"} {
		if _, err := s.EnqueueImport(ImportItem{ASIN: asin, BookID: &bookID, Matched: true, MatchBookID: 7}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Millisecond)
	}
	if _, err := s.NextImport(time.Now()); err != nil { // A1 running when the app stops
		t.Fatal(err)
	}
	s.Close()

	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if n, err := s.RequeueRunningImports(); err != nil || n != 1 {
		t.Fatalf("RequeueRunningImports = %d, %v; want 1", n, err)
	}
	it, err := s.NextImport(time.Now())
	if err != nil || it == nil || it.ASIN != "A1" || it.BookID == nil || *it.BookID != 7 || !it.Matched {
		t.Errorf("NextImport after restart = %+v, %v; want A1 with its book", it, err)
	}
}

func TestImportQueue_CancelAndClear(t *testing.T) {
	s := openTestStore(t)
	for _, asin := range []string{"A1", "A2", "A3"} {
		if _, err := s.EnqueueImport(ImportItem{ASIN: asin}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Millisecond)
	}
	running, _ := s.NextImport(time.Now()) // A1
	if ok, err := s.CancelQueuedImport("A1"); err != nil || ok {
		t.Errorf("CancelQueuedImport(running) = %v, %v; want refused", ok, err)
	}
	if ok, err := s.CancelQueuedImport("A2"); err != nil || !ok {
		t.Errorf("CancelQueuedImport(A2) = %v, %v; want removed", ok, err)
	}
	if n, carryOn, err := s.CancelQueuedImports(); err != nil || n != 1 || carryOn != 1 {
		t.Errorf("CancelQueuedImports = %d, %d, %v; want 1 cancelled, the running one carrying on", n, carryOn, err)
	}
	running.Status, running.Message = ImportFailed, "nope"
	if err := s.FinishImport(*running); err != nil {
		t.Fatal(err)
	}
	if err := s.ClearAddedImports(); err != nil {
		t.Fatal(err)
	}
	if q, _ := s.ImportQueue(); len(q) != 1 {
		t.Errorf("queue = %+v, want the failed import kept", q)
	}
	if ok, err := s.RemoveFinishedImport("A1"); err != nil || !ok {
		t.Errorf("RemoveFinishedImport = %v, %v", ok, err)
	}
	if q, _ := s.ImportQueue(); len(q) != 0 {
		t.Errorf("queue = %+v, want empty", q)
	}
}

func TestImportQueue_FinishNeedsAFinishedStatus(t *testing.T) {
	s := openTestStore(t)
	if err := s.FinishImport(ImportItem{ASIN: "A1", Status: ImportQueued}); err == nil {
		t.Error("FinishImport(queued) = nil, want an error")
	}
}

func TestImportQueue_SentImportIsCheckedAndCantBeCancelled(t *testing.T) {
	s := openTestStore(t)
	if _, err := s.EnqueueImport(ImportItem{ASIN: "A1"}); err != nil {
		t.Fatal(err)
	}
	it, _ := s.NextImport(time.Now())
	if err := s.SetPendingImport("A1", nil); err != nil { // sent to Hardcover
		t.Fatal(err)
	}
	if err := s.RetryImport(it.ASIN, time.Now(), "Hardcover is still fetching it", false); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.QueuedImport("A1"); got.Status != ImportChecking {
		t.Fatalf("status = %q, want checking", got.Status)
	}
	if ok, err := s.CancelQueuedImport("A1"); err != nil || ok {
		t.Errorf("CancelQueuedImport(sent) = %v, %v; want refused", ok, err)
	}
	if n, carryOn, err := s.CancelQueuedImports(); err != nil || n != 0 || carryOn != 1 {
		t.Errorf("CancelQueuedImports = %d, %d, %v; want 0 cancelled, 1 carrying on", n, carryOn, err)
	}
	// It is still picked up for its check.
	if next, _ := s.NextImport(time.Now().Add(time.Second)); next == nil || next.ASIN != "A1" {
		t.Errorf("NextImport = %+v, want the check", next)
	}
	// Left running (say, its outcome couldn't be saved), it comes back as a check.
	if n, _ := s.RequeueRunningImports(); n != 1 {
		t.Errorf("RequeueRunningImports = %d, want 1", n)
	}
	if got, _ := s.QueuedImport("A1"); got.Status != ImportChecking {
		t.Errorf("status after requeue = %q, want checking", got.Status)
	}
}

func TestImportQueue_FailuresInARowOnly(t *testing.T) {
	s := openTestStore(t)
	if _, err := s.EnqueueImport(ImportItem{ASIN: "A1"}); err != nil {
		t.Fatal(err)
	}
	step := func(failed bool) ImportItem {
		t.Helper()
		if _, err := s.NextImport(time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		if err := s.RetryImport("A1", time.Now(), "", failed); err != nil {
			t.Fatal(err)
		}
		it, _ := s.QueuedImport("A1")
		return *it
	}
	step(true)
	step(true)
	if it := step(false); it.Failures != 0 || it.Attempts != 3 {
		t.Errorf("after a good check: %+v, want failures reset, 3 attempts", it)
	}
	if it := step(true); it.Failures != 1 {
		t.Errorf("failures = %d, want 1", it.Failures)
	}
}

func TestEnqueueImports_KeepsOrderAndSkipsWaiting(t *testing.T) {
	s := openTestStore(t)
	if _, err := s.EnqueueImport(ImportItem{ASIN: "A2"}); err != nil {
		t.Fatal(err)
	}
	n, err := s.EnqueueImports([]ImportItem{{ASIN: "A3"}, {ASIN: "A2"}, {ASIN: "A1"}})
	if err != nil || n != 2 {
		t.Fatalf("EnqueueImports = %d, %v; want 2 (A2 was waiting)", n, err)
	}
	q, _ := s.ImportQueue()
	var order []string
	for _, it := range q {
		order = append(order, it.ASIN)
	}
	if len(order) != 3 || order[0] != "A2" || order[1] != "A3" || order[2] != "A1" {
		t.Errorf("order = %v, want A2 A3 A1", order)
	}
}
