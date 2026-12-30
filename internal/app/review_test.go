package app

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/kbuechl/audible-hardcover-sync/internal/hardcover"
	"github.com/kbuechl/audible-hardcover-sync/internal/state"
)

func seedReview(t *testing.T, a *App, mode string) {
	t.Helper()
	for _, b := range []state.ReviewBook{
		{ASIN: "A1", Title: "Dune", Status: state.StatusFinished},
		{ASIN: "A2", Title: "Dune Messiah", Shared: true, Status: state.StatusInProgress},
		{ASIN: "A3", Title: "Emma", Status: state.StatusFinished},
		{ASIN: "A4", Title: "Persuasion", Status: state.StatusFinished},
	} {
		if err := a.store.SeeReviewBook(b); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.store.SetDecision([]string{"A3"}, state.DecisionSync); err != nil {
		t.Fatal(err)
	}
	if err := a.store.SetDecision([]string{"A4"}, state.DecisionNotWanted); err != nil {
		t.Fatal(err)
	}
	if err := a.SavePreferences(state.Preferences{SyncInterval: "30m", MatchConfidence: "strict", SyncMode: mode}); err != nil {
		t.Fatal(err)
	}
}

func asinsOf(items []ReviewItem) []string {
	out := []string{}
	for _, it := range items {
		out = append(out, it.ASIN)
	}
	return out
}

func TestReviewBooks(t *testing.T) {
	tests := []struct {
		name         string
		mode, filter string
		q            string
		want         []string
	}{
		{"waiting confirm_all", "confirm_all", "waiting", "", []string{"A1", "A2"}},
		{"waiting confirm_shared", "confirm_shared", "waiting", "", []string{"A2"}},
		{"waiting skip_shared excludes shared", "skip_shared", "waiting", "", []string{}},
		{"waiting all", "all", "waiting", "", []string{}},
		{"synced", "confirm_all", "synced", "", []string{"A3"}},
		{"not wanted", "confirm_all", "not_wanted", "", []string{"A4"}},
		{"search is case-insensitive substring", "confirm_all", "waiting", "DUNE m", []string{"A2"}},
		{"search no match", "confirm_all", "waiting", "zzz", []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := newTestApp(t, nil)
			seedReview(t, a, tt.mode)
			items, err := a.ReviewBooks(tt.filter, tt.q)
			if err != nil {
				t.Fatal(err)
			}
			got := asinsOf(items)
			if len(got) == len(tt.want) {
				// order is newest first; compare as sets
				m := map[string]bool{}
				for _, g := range got {
					m[g] = true
				}
				for _, w := range tt.want {
					delete(m, w)
				}
				if len(m) == 0 {
					return
				}
			}
			t.Errorf("ReviewBooks(%q, %q) = %v, want %v", tt.filter, tt.q, got, tt.want)
		})
	}
}

func TestReviewBooks_UnknownFilterAndCanRemove(t *testing.T) {
	a := newTestApp(t, nil)
	seedReview(t, a, "confirm_all")
	if _, err := a.ReviewBooks("bogus", ""); err == nil {
		t.Error("unknown filter accepted")
	}
	if err := a.store.RecordAction(state.SyncAction{ASIN: "A3", Kind: state.ActionInserted}); err != nil {
		t.Fatal(err)
	}
	items, err := a.ReviewBooks("synced", "")
	if err != nil || len(items) != 1 || !items[0].CanRemove {
		t.Errorf("synced = %+v, %v; want one removable item", items, err)
	}
	items, _ = a.ReviewBooks("not_wanted", "")
	if len(items) != 1 || items[0].CanRemove {
		t.Errorf("not_wanted = %+v, want one non-removable item", items)
	}
}

func TestWaitingCountFollowsMode(t *testing.T) {
	a := newTestApp(t, nil)
	seedReview(t, a, "confirm_all")
	if n, err := a.WaitingCount(); err != nil || n != 2 {
		t.Errorf("confirm_all = %d, %v; want 2", n, err)
	}
	seedReview(t, a, "all")
	if n, _ := a.WaitingCount(); n != 0 {
		t.Errorf("all = %d, want 0", n)
	}
}

func TestSetReviewDecision(t *testing.T) {
	a := newTestApp(t, nil)
	seedReview(t, a, "confirm_all")
	if err := a.SetReviewDecision([]string{"A1"}, state.DecisionSync); err != nil {
		t.Fatal(err)
	}
	if rb, _ := a.store.ReviewBook("A1"); rb.Decision != state.DecisionSync {
		t.Errorf("decision = %q", rb.Decision)
	}
	if err := a.SetReviewDecision([]string{"nope"}, state.DecisionSync); !errors.Is(err, state.ErrUnknownASIN) {
		t.Errorf("unknown ASIN error = %v, want ErrUnknownASIN", err)
	}
}

func TestHiddenFromMatches(t *testing.T) {
	a := newTestApp(t, nil)
	seedReview(t, a, "confirm_shared")
	got, err := a.HiddenFromMatches([]string{"A1", "A2", "A3", "A4", "unseen"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"A2": true, "A4": true} // held shared, Not wanted
	if !reflect.DeepEqual(got, want) {
		t.Errorf("confirm_shared hidden = %v, want %v", got, want)
	}
	seedReview(t, a, "all")
	got, _ = a.HiddenFromMatches([]string{"A1", "A2", "A3", "A4"})
	if !reflect.DeepEqual(got, map[string]bool{"A4": true}) {
		t.Errorf("all hidden = %v, want only A4", got)
	}
}

func TestHiddenFromMatches_UnseenBook(t *testing.T) {
	a := newTestApp(t, nil)
	seedReview(t, a, "confirm_all")
	got, err := a.HiddenFromMatches([]string{"unseen"})
	if err != nil || !got["unseen"] {
		t.Errorf("confirm_all unseen hidden = %v, %v; want hidden", got, err)
	}
	seedReview(t, a, "confirm_shared")
	if got, _ := a.HiddenFromMatches([]string{"unseen"}); got["unseen"] {
		t.Errorf("confirm_shared unseen hidden = %v; want shown", got)
	}
}

// fakeRemover records Remove's Hardcover calls in order.
type fakeRemover struct {
	details  map[int64]*hardcover.UserBookDetails
	entries  map[int64]int64 // book id → the user's library entry
	asinBook int64           // the book Hardcover links the ASIN to, 0 for none
	lookups  []int64         // book ids UserBookIDForBook was asked about
	failOn   string
	calls    []string
}

func (f *fakeRemover) step(s string) error {
	f.calls = append(f.calls, s)
	if f.failOn == s {
		return errors.New("hardcover down")
	}
	return nil
}
func (f *fakeRemover) UserBookDetails(_ context.Context, id int64) (*hardcover.UserBookDetails, error) {
	return f.details[id], nil
}
func (f *fakeRemover) DeleteUserBook(_ context.Context, id int64) error {
	return f.step("delete entry " + itoa(id))
}
func (f *fakeRemover) DeleteRead(_ context.Context, id int64) error {
	return f.step("delete read " + itoa(id))
}
func (f *fakeRemover) UpdateUserBookStatus(_ context.Context, id int64, statusID int, _ *int, _ *time.Time, editionID *int64) (hardcover.Entry, error) {
	call := "status " + itoa(id) + " " + itoa(int64(statusID))
	if editionID != nil {
		call += " edition " + itoa(*editionID)
	}
	return hardcover.Entry{}, f.step(call)
}

func (f *fakeRemover) FindBookByISBN(_ context.Context, _, _ string) (hardcover.BookMatch, bool, error) {
	if f.asinBook == 0 {
		return hardcover.BookMatch{}, false, nil
	}
	return hardcover.BookMatch{BookID: f.asinBook}, true, nil
}

func (f *fakeRemover) UserBookForBook(_ context.Context, bookID int64) (hardcover.LibraryEntry, bool, error) {
	f.lookups = append(f.lookups, bookID)
	id, ok := f.entries[bookID]
	return hardcover.LibraryEntry{ID: id, BookID: bookID, Title: "Book " + itoa(bookID)}, ok, nil
}

// confirmRemove does what the dialog does: preview, then Remove with the
// preview's token.
func confirmRemove(t *testing.T, a *App, asin string) error {
	t.Helper()
	p, err := a.PreviewRemove(context.Background(), asin)
	if err != nil {
		return err
	}
	return a.Remove(context.Background(), asin, p.Token)
}

func (f *fakeRemover) ClearReadFinishDate(_ context.Context, id int64) error {
	return f.step("clear date " + itoa(id))
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func intp(n int) *int { return &n }

func seedActions(t *testing.T, a *App, acts ...state.SyncAction) {
	t.Helper()
	if err := a.store.SeeReviewBook(state.ReviewBook{ASIN: "B1", Title: "Dune", Status: state.StatusFinished}); err != nil {
		t.Fatal(err)
	}
	if err := a.store.SetDecision([]string{"B1"}, state.DecisionSync); err != nil {
		t.Fatal(err)
	}
	for _, act := range acts {
		act.ASIN = "B1"
		if err := a.store.RecordAction(act); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPreviewRemove(t *testing.T) {
	inserted := state.SyncAction{Kind: state.ActionInserted, UserBookID: 200, Rating: intp(4), CreatedReadIDs: []int64{11}}
	relisten := state.SyncAction{Kind: state.ActionReadStarted, UserBookID: 200, ReadID: 12}
	promoted := state.SyncAction{Kind: state.ActionPromoted, UserBookID: 200, PrevStatusID: hardcover.StatusWantToRead, PriorReadIDs: []int64{5}, CreatedReadIDs: []int64{11}}
	tests := []struct {
		name    string
		acts    []state.SyncAction
		details *hardcover.UserBookDetails
		want    RemovePreview
	}{
		{"inserted, untouched", []state.SyncAction{inserted, relisten},
			&hardcover.UserBookDetails{Rating: ptrFloat(4), ReadIDs: []int64{11, 12}},
			RemovePreview{Deletes: []string{"the re-listen read the sync started", "the book from your Hardcover library"}, AlsoDeletes: []string{}}},
		{"user rating, review, notes and reads", []state.SyncAction{inserted},
			&hardcover.UserBookDetails{Rating: ptrFloat(3.5), HasReview: true, HasNotes: true, ReadIDs: []int64{11, 30, 31}},
			RemovePreview{Deletes: []string{"the book from your Hardcover library"},
				AlsoDeletes: []string{"your 3.5-star rating", "your review", "your private notes", "2 reads you added"}}},
		{"rating when the app sent none", []state.SyncAction{{Kind: state.ActionInserted, UserBookID: 200}},
			&hardcover.UserBookDetails{Rating: ptrFloat(4), ReadIDs: []int64{30}},
			RemovePreview{Deletes: []string{"the book from your Hardcover library"}, AlsoDeletes: []string{"your 4-star rating", "1 read you added"}}},
		{"entry already gone", []state.SyncAction{inserted, relisten}, nil,
			RemovePreview{Deletes: []string{"the re-listen read the sync started"}, AlsoDeletes: []string{}}},
		{"promoted keeps the entry, so nothing else goes", []state.SyncAction{promoted},
			&hardcover.UserBookDetails{Rating: ptrFloat(2), HasReview: true, ReadIDs: []int64{5, 11}},
			RemovePreview{Deletes: []string{"the reads the sync added, and moves the book back to Want to Read"}, AlsoDeletes: []string{}}},
		{"finished from Currently Reading moves back", []state.SyncAction{{Kind: state.ActionPromoted, UserBookID: 200, PrevStatusID: hardcover.StatusCurrentlyReading}},
			&hardcover.UserBookDetails{ReadIDs: []int64{5}},
			RemovePreview{Deletes: []string{"the reads the sync added, and moves the book back to Currently Reading"}, AlsoDeletes: []string{}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := newTestApp(t, nil)
			a.removeHC = &fakeRemover{details: map[int64]*hardcover.UserBookDetails{200: tt.details}}
			seedActions(t, a, tt.acts...)
			got, err := a.PreviewRemove(context.Background(), "B1")
			if got.Token == "" {
				t.Error("preview has no token")
			}
			got.Token = ""
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("PreviewRemove() = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestRemove(t *testing.T) {
	tests := []struct {
		name      string
		acts      []state.SyncAction
		details   *hardcover.UserBookDetails
		failOn    string
		wantCalls []string
		wantErr   bool
	}{
		{"inserted then re-listen: read, then entry",
			[]state.SyncAction{{Kind: state.ActionInserted, UserBookID: 200, CreatedReadIDs: []int64{11}}, {Kind: state.ActionReadStarted, UserBookID: 200, ReadID: 12}},
			&hardcover.UserBookDetails{}, "",
			[]string{"delete read 12", "delete entry 200"}, false},
		{"promoted: only created reads, back to Want to Read",
			[]state.SyncAction{{Kind: state.ActionPromoted, UserBookID: 200, PrevStatusID: hardcover.StatusWantToRead, PriorReadIDs: []int64{5}, CreatedReadIDs: []int64{11}}},
			&hardcover.UserBookDetails{ReadIDs: []int64{5, 11, 30}}, "",
			[]string{"delete read 11", "status 200 1"}, false},
		{"finished from Currently Reading: back to Currently Reading",
			[]state.SyncAction{{Kind: state.ActionPromoted, UserBookID: 200, PrevStatusID: hardcover.StatusCurrentlyReading, PriorReadIDs: []int64{5}}},
			&hardcover.UserBookDetails{ReadIDs: []int64{5}}, "",
			[]string{"status 200 2"}, false},
		{"finished in place: status back, then the read's finish date cleared",
			[]state.SyncAction{{Kind: state.ActionPromoted, UserBookID: 200, PrevStatusID: hardcover.StatusCurrentlyReading, PriorReadIDs: []int64{5}, ReadID: 5}},
			&hardcover.UserBookDetails{ReadIDs: []int64{5}}, "",
			[]string{"status 200 2", "clear date 5"}, false},
		{"finished-in-place read since deleted: left alone",
			[]state.SyncAction{{Kind: state.ActionPromoted, UserBookID: 200, PrevStatusID: hardcover.StatusCurrentlyReading, ReadID: 5}},
			&hardcover.UserBookDetails{ReadIDs: []int64{}}, "",
			[]string{"status 200 2"}, false},
		{"switched edition is put back",
			[]state.SyncAction{{Kind: state.ActionPromoted, UserBookID: 200, PrevStatusID: hardcover.StatusWantToRead, PrevEditionID: 7, SetEditionID: 42}},
			&hardcover.UserBookDetails{EditionID: ptrInt64(42)}, "",
			[]string{"status 200 1 edition 7"}, false},
		{"switched edition, none before: audiobook stays",
			[]state.SyncAction{{Kind: state.ActionPromoted, UserBookID: 200, PrevStatusID: hardcover.StatusWantToRead, SetEditionID: 42}},
			&hardcover.UserBookDetails{EditionID: ptrInt64(42)}, "",
			[]string{"status 200 1"}, false},
		{"user picked another edition since: kept",
			[]state.SyncAction{{Kind: state.ActionPromoted, UserBookID: 200, PrevStatusID: hardcover.StatusWantToRead, PrevEditionID: 7, SetEditionID: 42}},
			&hardcover.UserBookDetails{EditionID: ptrInt64(50)}, "",
			[]string{"status 200 1"}, false},
		{"promoted entry already gone: success",
			[]state.SyncAction{{Kind: state.ActionPromoted, UserBookID: 200, PrevStatusID: hardcover.StatusWantToRead, CreatedReadIDs: []int64{11}}},
			nil, "",
			[]string{"delete read 11"}, false},
		{"inserted entry already gone: success",
			[]state.SyncAction{{Kind: state.ActionInserted, UserBookID: 200}},
			nil, "",
			[]string{"delete entry 200"}, false},
		{"hardcover error aborts",
			[]state.SyncAction{{Kind: state.ActionInserted, UserBookID: 200}, {Kind: state.ActionReadStarted, UserBookID: 200, ReadID: 12}},
			&hardcover.UserBookDetails{}, "delete entry 200",
			[]string{"delete read 12", "delete entry 200"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := newTestApp(t, nil)
			f := &fakeRemover{details: map[int64]*hardcover.UserBookDetails{200: tt.details}, failOn: tt.failOn}
			a.removeHC = f
			seedActions(t, a, tt.acts...)
			err := confirmRemove(t, a, "B1")
			if (err != nil) != tt.wantErr {
				t.Fatalf("Remove() error = %v, wantErr %v", err, tt.wantErr)
			}
			if !reflect.DeepEqual(f.calls, tt.wantCalls) {
				t.Errorf("calls = %v, want %v", f.calls, tt.wantCalls)
			}
			has, _ := a.store.HasActions("B1")
			rb, _ := a.store.ReviewBook("B1")
			if tt.wantErr {
				if !has || rb.Decision != state.DecisionSync {
					t.Errorf("after failure: actions kept=%v decision=%q, want kept and sync", has, rb.Decision)
				}
				return
			}
			if has || rb.Decision != state.DecisionNotWanted {
				t.Errorf("after remove: actions kept=%v decision=%q, want cleared and not_wanted", has, rb.Decision)
			}
		})
	}
}

func TestRemove_UnknownASINMakesNoHardcoverCalls(t *testing.T) {
	a := newTestApp(t, nil)
	f := &fakeRemover{asinBook: 88, entries: map[int64]int64{88: 400}}
	a.removeHC = f
	if _, err := a.PreviewRemove(context.Background(), "B1"); !errors.Is(err, state.ErrUnknownASIN) {
		t.Errorf("PreviewRemove() error = %v, want ErrUnknownASIN", err)
	}
	if err := a.Remove(context.Background(), "B1", "anything"); !errors.Is(err, state.ErrUnknownASIN) {
		t.Errorf("Remove() error = %v, want ErrUnknownASIN", err)
	}
	if len(f.calls) != 0 || len(f.lookups) != 0 {
		t.Errorf("Hardcover calls = %v, lookups = %v; want none", f.calls, f.lookups)
	}
}

func TestRemove_TwiceKeepsTheOriginalEntry(t *testing.T) {
	// The first Remove undoes a promotion; a second must not escalate to
	// deleting the user's own entry once the log is gone.
	a := newTestApp(t, nil)
	book := int64(77)
	f := &fakeRemover{details: map[int64]*hardcover.UserBookDetails{200: {ReadIDs: []int64{5}}}, entries: map[int64]int64{77: 200}, asinBook: 77}
	a.removeHC = f
	seedActions(t, a, state.SyncAction{Kind: state.ActionPromoted, UserBookID: 200, PrevStatusID: hardcover.StatusWantToRead, PriorReadIDs: []int64{5}})
	a.store.Upsert(state.BookState{ASIN: "B1", HardcoverBookID: &book})
	p, err := a.PreviewRemove(context.Background(), "B1")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Remove(context.Background(), "B1", p.Token); err != nil {
		t.Fatal(err)
	}
	if _, err := a.PreviewRemove(context.Background(), "B1"); !errors.Is(err, ErrNotSyncing) {
		t.Errorf("second preview = %v, want ErrNotSyncing", err)
	}
	if err := a.Remove(context.Background(), "B1", p.Token); !errors.Is(err, ErrNotSyncing) {
		t.Errorf("second Remove = %v, want ErrNotSyncing", err)
	}
	for _, c := range f.calls {
		if c == "delete entry 200" {
			t.Fatalf("calls = %v: the original entry was deleted", f.calls)
		}
	}
}

func TestRemove_StaleConfirmDeletesNothing(t *testing.T) {
	a := newTestApp(t, nil)
	f := &fakeRemover{details: map[int64]*hardcover.UserBookDetails{200: {}}}
	a.removeHC = f
	seedActions(t, a, state.SyncAction{Kind: state.ActionReadStarted, UserBookID: 200, ReadID: 12})
	p, err := a.PreviewRemove(context.Background(), "B1")
	if err != nil {
		t.Fatal(err)
	}
	// The sync writes again before the confirm: the plan now differs.
	a.store.RecordAction(state.SyncAction{ASIN: "B1", Kind: state.ActionInserted, UserBookID: 200})
	if err := a.Remove(context.Background(), "B1", p.Token); !errors.Is(err, ErrRemovePlanChanged) {
		t.Errorf("Remove(stale) = %v, want ErrRemovePlanChanged", err)
	}
	if err := a.Remove(context.Background(), "B1", ""); !errors.Is(err, ErrRemovePlanChanged) {
		t.Errorf("Remove(no token) = %v, want ErrRemovePlanChanged", err)
	}
	if len(f.calls) != 0 {
		t.Errorf("calls = %v, want none", f.calls)
	}
}

func TestRemove_StaleEditionRecordIsNotATarget(t *testing.T) {
	// The book is matched to 77 now; an edition record from an earlier
	// manual match still names 55, where the user has an unrelated entry.
	a := newTestApp(t, nil)
	book := int64(77)
	a.store.SeeReviewBook(state.ReviewBook{ASIN: "B9", Title: "Dune", FirstSeen: time.Now()})
	a.store.SetDecision([]string{"B9"}, state.DecisionSync)
	a.store.Upsert(state.BookState{ASIN: "B9", HardcoverBookID: &book})
	a.store.SetEdition(state.EditionRecord{ASIN: "B9", BookID: 55})
	f := &fakeRemover{entries: map[int64]int64{55: 500}, details: map[int64]*hardcover.UserBookDetails{500: {}}}
	a.removeHC = f
	if _, err := a.PreviewRemove(context.Background(), "B9"); !errors.Is(err, ErrNotInLibrary) {
		t.Errorf("PreviewRemove() = %v, want ErrNotInLibrary", err)
	}
	if slices.Contains(f.lookups, 55) {
		t.Errorf("lookups = %v: the stale edition record's book was tried", f.lookups)
	}
}

func TestRemove_EntriesOnTwoBooksAreRefused(t *testing.T) {
	a := newTestApp(t, nil)
	book := int64(77)
	a.store.SeeReviewBook(state.ReviewBook{ASIN: "B9", Title: "Dune", FirstSeen: time.Now()})
	a.store.SetDecision([]string{"B9"}, state.DecisionSync)
	a.store.Upsert(state.BookState{ASIN: "B9", HardcoverBookID: &book})
	f := &fakeRemover{asinBook: 88, entries: map[int64]int64{77: 300, 88: 400}}
	a.removeHC = f
	if _, err := a.PreviewRemove(context.Background(), "B9"); !errors.Is(err, ErrAmbiguousEntry) {
		t.Errorf("PreviewRemove() = %v, want ErrAmbiguousEntry", err)
	}
	if len(f.calls) != 0 {
		t.Errorf("calls = %v, want none", f.calls)
	}
}

func TestRemove_UnloggedPreviewNamesTheTarget(t *testing.T) {
	a := newTestApp(t, nil)
	book := int64(77)
	a.store.SeeReviewBook(state.ReviewBook{ASIN: "B9", Title: "Dune", FirstSeen: time.Now()})
	a.store.SetDecision([]string{"B9"}, state.DecisionSync)
	a.store.Upsert(state.BookState{ASIN: "B9", HardcoverBookID: &book})
	a.removeHC = &fakeRemover{entries: map[int64]int64{77: 300}, details: map[int64]*hardcover.UserBookDetails{300: {}}}
	p, err := a.PreviewRemove(context.Background(), "B9")
	if err != nil {
		t.Fatal(err)
	}
	if p.TargetTitle != "Book 77" || !p.Unlogged {
		t.Errorf("preview = %+v, want the target book named", p)
	}
}

func ptrFloat(f float64) *float64 { return &f }

func ptrInt64(n int64) *int64 { return &n }

// Remove forgets the sync state, so turning the book back to Sync adds it
// to Hardcover again instead of taking the unchanged shortcut.
func TestRemoveForgetsSyncState(t *testing.T) {
	a := newTestApp(t, nil)
	a.removeHC = &fakeRemover{details: map[int64]*hardcover.UserBookDetails{200: {}}}
	seedActions(t, a, state.SyncAction{Kind: state.ActionInserted, UserBookID: 200})
	bookID := int64(777)
	if err := a.store.Upsert(state.BookState{ASIN: "B1", Status: state.StatusFinished, HardcoverBookID: &bookID}); err != nil {
		t.Fatal(err)
	}
	if err := confirmRemove(t, a, "B1"); err != nil {
		t.Fatal(err)
	}
	if bs, _ := a.store.Get("B1"); bs != nil {
		t.Errorf("sync state = %+v, want forgotten", bs)
	}
	has, _ := a.store.HasActions("B1")
	rb, _ := a.store.ReviewBook("B1")
	if has || rb.Decision != state.DecisionNotWanted {
		t.Errorf("actions kept=%v decision=%q, want cleared and not_wanted", has, rb.Decision)
	}
}

// A promoted book whose second read delete fails keeps its log; the retry
// deletes the already-gone read again (a no-op on Hardcover) and finishes.
func TestRemove_PromotedPartialFailureRetries(t *testing.T) {
	a := newTestApp(t, nil)
	f := &fakeRemover{details: map[int64]*hardcover.UserBookDetails{200: {}}, failOn: "delete read 12"}
	a.removeHC = f
	seedActions(t, a, state.SyncAction{Kind: state.ActionPromoted, UserBookID: 200, PrevStatusID: hardcover.StatusWantToRead, CreatedReadIDs: []int64{11, 12}})
	if err := confirmRemove(t, a, "B1"); err == nil {
		t.Fatal("Remove() error = nil, want the read delete failure")
	}
	if has, _ := a.store.HasActions("B1"); !has {
		t.Fatal("actions cleared after a failure, want kept for retry")
	}
	f.failOn, f.calls = "", nil
	if err := confirmRemove(t, a, "B1"); err != nil {
		t.Fatalf("retry Remove() error = %v", err)
	}
	if want := []string{"delete read 11", "delete read 12", "status 200 1"}; !reflect.DeepEqual(f.calls, want) {
		t.Errorf("retry calls = %v, want %v", f.calls, want)
	}
	has, _ := a.store.HasActions("B1")
	rb, _ := a.store.ReviewBook("B1")
	if has || rb.Decision != state.DecisionNotWanted {
		t.Errorf("actions kept=%v decision=%q, want cleared and not_wanted", has, rb.Decision)
	}
}

func TestRemove_UnloggedSyncedBookDeletesTheLibraryEntry(t *testing.T) {
	// A book the sync matched but logged no write for (already on the
	// shelf, or synced before the log existed) can still be removed: the
	// user's whole entry goes, and the preview says so.
	a := newTestApp(t, nil)
	book := int64(77)
	a.store.SeeReviewBook(state.ReviewBook{ASIN: "B9", Title: "Dune", FirstSeen: time.Now()})
	a.store.SetDecision([]string{"B9"}, state.DecisionSync)
	a.store.Upsert(state.BookState{ASIN: "B9", Title: "Dune", Status: state.StatusFinished, HardcoverBookID: &book})
	rating := 4.5
	f := &fakeRemover{
		entries: map[int64]int64{77: 300},
		details: map[int64]*hardcover.UserBookDetails{300: {Rating: &rating, HasReview: true, ReadIDs: []int64{1, 2}}},
	}
	a.removeHC = f

	items, err := a.ReviewBooks("synced", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || !items[0].CanRemove {
		t.Fatalf("items = %+v, want B9 removable", items)
	}
	p, err := a.PreviewRemove(context.Background(), "B9")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"your 4.5-star rating", "your review", "its 2 reads, with their dates"}
	if !p.Unlogged || !reflect.DeepEqual(p.AlsoDeletes, want) {
		t.Errorf("preview = %+v, want unlogged with %v", p, want)
	}
	if err := confirmRemove(t, a, "B9"); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(f.calls, []string{"delete entry 300"}) {
		t.Errorf("calls = %v", f.calls)
	}
	rb, _ := a.store.ReviewBook("B9")
	if rb.Decision != state.DecisionNotWanted {
		t.Errorf("decision = %q, want not_wanted", rb.Decision)
	}
}

func TestRemove_UnloggedBookNotInTheLibrary(t *testing.T) {
	a := newTestApp(t, nil)
	book := int64(77)
	a.store.SeeReviewBook(state.ReviewBook{ASIN: "B9", Title: "Dune", FirstSeen: time.Now()})
	a.store.SetDecision([]string{"B9"}, state.DecisionSync)
	a.store.Upsert(state.BookState{ASIN: "B9", HardcoverBookID: &book})
	a.removeHC = &fakeRemover{}
	if _, err := a.PreviewRemove(context.Background(), "B9"); !errors.Is(err, ErrNotInLibrary) {
		t.Errorf("PreviewRemove() = %v, want ErrNotInLibrary", err)
	}
	if err := confirmRemove(t, a, "B9"); !errors.Is(err, ErrNotInLibrary) {
		t.Errorf("Remove() = %v, want ErrNotInLibrary", err)
	}
}

func TestRemove_FindsTheEntryWhereHardcoverLinksTheASIN(t *testing.T) {
	// The sync matched book 77, but the user's entry is on book 88, where
	// Hardcover now has the ASIN (books get merged and moved).
	a := newTestApp(t, nil)
	book := int64(77)
	a.store.SeeReviewBook(state.ReviewBook{ASIN: "B9", Title: "Dune", FirstSeen: time.Now()})
	a.store.SetDecision([]string{"B9"}, state.DecisionSync)
	a.store.Upsert(state.BookState{ASIN: "B9", HardcoverBookID: &book})
	f := &fakeRemover{
		asinBook: 88,
		entries:  map[int64]int64{88: 400},
		details:  map[int64]*hardcover.UserBookDetails{400: {}},
	}
	a.removeHC = f
	if _, err := a.PreviewRemove(context.Background(), "B9"); err != nil {
		t.Fatalf("PreviewRemove() = %v", err)
	}
	if err := confirmRemove(t, a, "B9"); err != nil {
		t.Fatalf("Remove() = %v", err)
	}
	if !reflect.DeepEqual(f.calls, []string{"delete entry 400"}) {
		t.Errorf("calls = %v, want the entry on book 88 deleted", f.calls)
	}
}

func TestRemove_BookWithNoSyncStateIsLookedUpByASIN(t *testing.T) {
	// Set to sync but never matched locally: Remove still finds the entry.
	a := newTestApp(t, nil)
	a.store.SeeReviewBook(state.ReviewBook{ASIN: "B9", Title: "Dune", FirstSeen: time.Now()})
	a.store.SetDecision([]string{"B9"}, state.DecisionSync)
	f := &fakeRemover{asinBook: 88, entries: map[int64]int64{88: 400}, details: map[int64]*hardcover.UserBookDetails{400: {}}}
	a.removeHC = f
	items, _ := a.ReviewBooks("synced", "")
	if len(items) != 1 || !items[0].CanRemove {
		t.Fatalf("items = %+v, want B9 removable", items)
	}
	if err := confirmRemove(t, a, "B9"); err != nil {
		t.Fatalf("Remove() = %v", err)
	}
}
