package app

import (
	"context"
	"errors"
	"reflect"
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
	details map[int64]*hardcover.UserBookDetails
	failOn  string
	calls   []string
	// entryEditions answers EntryEditions by entry id.
	entryEditions map[int64]fakeEntryEditions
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

func (f *fakeRemover) EntryEditions(_ context.Context, id int64) (*int64, []hardcover.ReadEdition, bool, error) {
	if f.entryEditions == nil {
		return nil, nil, false, nil
	}
	e := f.entryEditions[id]
	return e.edition, e.reads, e.found, nil
}
func (f *fakeRemover) SetEntryEdition(_ context.Context, id, edition int64) error {
	return f.step("entry " + itoa(id) + " edition " + itoa(edition))
}
func (f *fakeRemover) SetReadEdition(_ context.Context, id, edition int64) error {
	return f.step("read " + itoa(id) + " edition " + itoa(edition))
}

type fakeEntryEditions struct {
	edition *int64
	reads   []hardcover.ReadEdition
	found   bool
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
	f := &fakeRemover{}
	a.removeHC = f
	if _, err := a.PreviewRemove(context.Background(), "B1"); !errors.Is(err, state.ErrUnknownASIN) {
		t.Errorf("PreviewRemove() error = %v, want ErrUnknownASIN", err)
	}
	if err := a.Remove(context.Background(), "B1", "anything"); !errors.Is(err, state.ErrUnknownASIN) {
		t.Errorf("Remove() error = %v, want ErrUnknownASIN", err)
	}
	if len(f.calls) != 0 {
		t.Errorf("Hardcover calls = %v, want none", f.calls)
	}
}

func TestRemove_TwiceKeepsTheOriginalEntry(t *testing.T) {
	// The first Remove undoes a promotion; a second must not escalate to
	// deleting the user's own entry once the log is gone.
	a := newTestApp(t, nil)
	book := int64(77)
	f := &fakeRemover{details: map[int64]*hardcover.UserBookDetails{200: {ReadIDs: []int64{5}}}}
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

func TestRemove_NoLoggedWrites(t *testing.T) {
	// Remove only undoes what the sync wrote: a synced book with no logged
	// write has no Remove and touches nothing on Hardcover.
	a := newTestApp(t, nil)
	f := &fakeRemover{}
	a.removeHC = f
	book := int64(77)
	a.store.SeeReviewBook(state.ReviewBook{ASIN: "B1", Title: "Dune", FirstSeen: time.Now()})
	a.store.SetDecision([]string{"B1"}, state.DecisionSync)
	a.store.Upsert(state.BookState{ASIN: "B1", HardcoverBookID: &book})
	items, _ := a.ReviewBooks("synced", "")
	if len(items) != 1 || items[0].CanRemove {
		t.Errorf("items = %+v, want B1 without Remove", items)
	}
	if _, err := a.PreviewRemove(context.Background(), "B1"); !errors.Is(err, ErrNothingToRemove) {
		t.Errorf("PreviewRemove() error = %v, want ErrNothingToRemove", err)
	}
	if err := a.Remove(context.Background(), "B1", "x"); !errors.Is(err, ErrNothingToRemove) {
		t.Errorf("Remove() error = %v, want ErrNothingToRemove", err)
	}
	if len(f.calls) != 0 {
		t.Errorf("calls = %v, want none", f.calls)
	}
}

func TestRemove_PutsBackAnEditionFix(t *testing.T) {
	a := newTestApp(t, nil)
	f := &fakeRemover{
		details: map[int64]*hardcover.UserBookDetails{200: {EditionID: ptrInt64(10)}},
		entryEditions: map[int64]fakeEntryEditions{200: {
			edition: ptrInt64(10), found: true,
			reads: []hardcover.ReadEdition{{ID: 5, EditionID: ptrInt64(10)}, {ID: 6, EditionID: ptrInt64(10)}},
		}},
	}
	a.removeHC = f
	seedActions(t, a,
		state.SyncAction{Kind: state.ActionPromoted, UserBookID: 200, PrevStatusID: hardcover.StatusWantToRead},
		state.SyncAction{Kind: state.ActionEditionFixed, UserBookID: 200, PrevEditionID: 7, SetEditionID: 10, CreatedReadIDs: []int64{5}})
	p, err := a.PreviewRemove(context.Background(), "B1")
	if err != nil || len(p.Deletes) != 2 {
		t.Fatalf("preview = %+v, %v; want the edition change listed", p, err)
	}
	if err := a.Remove(context.Background(), "B1", p.Token); err != nil {
		t.Fatal(err)
	}
	// Newest first: the read it moved goes back, then the edition; read 6
	// (moved by the user) stays, then the promotion is undone. The action
	// was logged before moved_read_ids existed, with the moved read in
	// CreatedReadIDs: it is read as moved.
	want := []string{"read 5 edition 7", "entry 200 edition 7", "status 200 1"}
	if !reflect.DeepEqual(f.calls, want) {
		t.Errorf("calls = %v, want %v", f.calls, want)
	}
}

func TestRemove_EditionFixTheUserChangedSinceIsKept(t *testing.T) {
	a := newTestApp(t, nil)
	f := &fakeRemover{
		details:       map[int64]*hardcover.UserBookDetails{200: {}},
		entryEditions: map[int64]fakeEntryEditions{200: {edition: ptrInt64(12), found: true}},
	}
	a.removeHC = f
	seedActions(t, a,
		state.SyncAction{Kind: state.ActionInserted, UserBookID: 200},
		state.SyncAction{Kind: state.ActionEditionFixed, UserBookID: 200, PrevEditionID: 7, SetEditionID: 10})
	if err := confirmRemove(t, a, "B1"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"delete entry 200"}; !reflect.DeepEqual(f.calls, want) {
		t.Errorf("calls = %v, want %v", f.calls, want)
	}
}

// Moving a read the user added onto another edition doesn't make it the
// app's: Remove still warns that it goes with the entry (review P1 #1).
func TestPreviewRemove_EditionFixKeepsUserReadsTheirs(t *testing.T) {
	for _, tc := range []struct {
		name string
		fix  state.SyncAction
	}{
		{"moved_read_ids", state.SyncAction{Kind: state.ActionEditionFixed, UserBookID: 200, PrevEditionID: 7, SetEditionID: 10, MovedReadIDs: []int64{5, 6}}},
		// Logged by the first build of Fix editions, before moved_read_ids.
		{"legacy created_read_ids", state.SyncAction{Kind: state.ActionEditionFixed, UserBookID: 200, PrevEditionID: 7, SetEditionID: 10, CreatedReadIDs: []int64{5, 6}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newTestApp(t, nil)
			a.removeHC = &fakeRemover{details: map[int64]*hardcover.UserBookDetails{200: {ReadIDs: []int64{5, 6}}}}
			// The app added the entry with read 5; the user added read 6.
			seedActions(t, a, state.SyncAction{Kind: state.ActionInserted, UserBookID: 200, CreatedReadIDs: []int64{5}})
			before, err := a.PreviewRemove(context.Background(), "B1")
			if err != nil || !reflect.DeepEqual(before.AlsoDeletes, []string{"1 read you added"}) {
				t.Fatalf("before the fix: %+v, %v", before.AlsoDeletes, err)
			}
			act := tc.fix
			act.ASIN = "B1"
			if err := a.store.RecordAction(act); err != nil {
				t.Fatal(err)
			}
			after, err := a.PreviewRemove(context.Background(), "B1")
			if err != nil || !reflect.DeepEqual(after.AlsoDeletes, []string{"1 read you added"}) {
				t.Errorf("after the fix: %+v, %v; want the user's read still listed", after.AlsoDeletes, err)
			}
			acts, _ := a.store.Actions("B1")
			if !reflect.DeepEqual(acts[0].CreatedReadIDs, []int64{5}) || !reflect.DeepEqual(acts[1].MovedReadIDs, []int64{5, 6}) || acts[1].CreatedReadIDs != nil {
				t.Errorf("actions = %+v, want the insert's read still created and the fix's reads moved", acts)
			}
		})
	}
}

// Put back clears the fix's action and leaves the insert's own reads
// classed as the app's.
func TestPreviewRemove_AfterPutBackOwnershipIsUnchanged(t *testing.T) {
	a := newTestApp(t, nil)
	a.removeHC = &fakeRemover{details: map[int64]*hardcover.UserBookDetails{200: {ReadIDs: []int64{5, 6}}}}
	seedActions(t, a,
		state.SyncAction{Kind: state.ActionInserted, UserBookID: 200, CreatedReadIDs: []int64{5}},
		state.SyncAction{Kind: state.ActionEditionFixed, UserBookID: 200, PrevEditionID: 7, SetEditionID: 10, MovedReadIDs: []int64{5, 6}})
	if err := a.store.ClearActionKind("B1", state.ActionEditionFixed); err != nil {
		t.Fatal(err)
	}
	p, err := a.PreviewRemove(context.Background(), "B1")
	if err != nil || !reflect.DeepEqual(p.AlsoDeletes, []string{"1 read you added"}) {
		t.Errorf("after put back: %+v, %v", p.AlsoDeletes, err)
	}
}

// A fix from an entry that had no edition can't be put back, so Remove
// doesn't say it will.
func TestPreviewRemove_NoEarlierEditionIsNotPromised(t *testing.T) {
	a := newTestApp(t, nil)
	a.removeHC = &fakeRemover{details: map[int64]*hardcover.UserBookDetails{200: {}}}
	seedActions(t, a,
		state.SyncAction{Kind: state.ActionInserted, UserBookID: 200},
		state.SyncAction{Kind: state.ActionEditionFixed, UserBookID: 200, SetEditionID: 10})
	p, err := a.PreviewRemove(context.Background(), "B1")
	if err != nil || !reflect.DeepEqual(p.Deletes, []string{"the book from your Hardcover library"}) {
		t.Errorf("deletes = %+v, %v", p.Deletes, err)
	}
}

// mover is a Hardcover entry whose edition and reads' editions change as
// they are set; failNext fails the named call once.
type mover struct {
	entry    *int64
	reads    []hardcover.ReadEdition
	failNext map[string]bool
	calls    []string
}

func (m *mover) EntryEditions(context.Context, int64) (*int64, []hardcover.ReadEdition, bool, error) {
	if m.entry == nil {
		return nil, nil, false, nil
	}
	ed := *m.entry
	return &ed, append([]hardcover.ReadEdition(nil), m.reads...), true, nil
}

func (m *mover) step(call string) error {
	m.calls = append(m.calls, call)
	if m.failNext[call] {
		delete(m.failNext, call)
		return errors.New("HTTP 502")
	}
	return nil
}

func (m *mover) SetEntryEdition(_ context.Context, id, edition int64) error {
	if err := m.step("entry " + itoa(edition)); err != nil {
		return err
	}
	m.entry = &edition
	return nil
}

func (m *mover) SetReadEdition(_ context.Context, id, edition int64) error {
	if err := m.step("read " + itoa(id) + " " + itoa(edition)); err != nil {
		return err
	}
	for i := range m.reads {
		if m.reads[i].ID == id {
			m.reads[i].EditionID = &edition
		}
	}
	return nil
}

func (m *mover) readEdition(id int64) int64 {
	for _, r := range m.reads {
		if r.ID == id {
			return *r.EditionID
		}
	}
	return 0
}

var fixAct = state.SyncAction{Kind: state.ActionEditionFixed, UserBookID: 200, PrevEditionID: 7, SetEditionID: 10, MovedReadIDs: []int64{1, 2, 3}}

func onTen() *mover {
	return &mover{entry: ptrInt64(10), failNext: map[string]bool{}, reads: []hardcover.ReadEdition{
		{ID: 1, EditionID: ptrInt64(10)}, {ID: 2, EditionID: ptrInt64(10)}, {ID: 3, EditionID: ptrInt64(10)}}}
}

// An undo that fails part way is finished by running it again (review P1
// #2): the entry stays on the audiobook edition until the reads are back.
func TestUndoEditionFix_ResumesAfterAReadFails(t *testing.T) {
	for _, failing := range []int64{1, 2} { // the first read, a middle one
		m := onTen()
		m.failNext["read "+itoa(failing)+" 7"] = true
		if err := UndoEditionFix(context.Background(), m, fixAct); err == nil {
			t.Fatalf("read %d: first undo succeeded", failing)
		}
		if *m.entry != 10 {
			t.Errorf("read %d: entry on %d after the failure, want still 10", failing, *m.entry)
		}
		if err := UndoEditionFix(context.Background(), m, fixAct); err != nil {
			t.Fatalf("read %d: retry: %v", failing, err)
		}
		if *m.entry != 7 || m.readEdition(1) != 7 || m.readEdition(2) != 7 || m.readEdition(3) != 7 {
			t.Errorf("read %d: entry %d reads %d %d %d, want all on 7", failing, *m.entry, m.readEdition(1), m.readEdition(2), m.readEdition(3))
		}
	}
}

// An undo stopped after the entry went back (a restart, or the order the
// first build used) puts the remaining reads back when run again.
func TestUndoEditionFix_EntryAlreadyBackFinishesTheReads(t *testing.T) {
	m := onTen()
	m.entry = ptrInt64(7)
	m.reads[0].EditionID = ptrInt64(7)
	if err := UndoEditionFix(context.Background(), m, fixAct); err != nil {
		t.Fatal(err)
	}
	if want := []string{"read 2 7", "read 3 7"}; !reflect.DeepEqual(m.calls, want) {
		t.Errorf("calls = %v, want %v", m.calls, want)
	}
}

// A read the user moved between attempts stays where they put it.
func TestUndoEditionFix_LeavesAReadTheUserMoved(t *testing.T) {
	m := onTen()
	m.failNext["read 2 7"] = true
	_ = UndoEditionFix(context.Background(), m, fixAct)
	m.reads[2].EditionID = ptrInt64(12) // the user moves read 3
	if err := UndoEditionFix(context.Background(), m, fixAct); err != nil {
		t.Fatal(err)
	}
	if m.readEdition(3) != 12 || m.readEdition(2) != 7 || *m.entry != 7 {
		t.Errorf("entry %d read 2 %d read 3 %d, want 7, 7 and the user's 12", *m.entry, m.readEdition(2), m.readEdition(3))
	}
}

// An entry the user put on a third edition is left alone, reads too.
func TestUndoEditionFix_EntryOnAThirdEditionIsLeftAlone(t *testing.T) {
	m := onTen()
	m.entry = ptrInt64(12)
	if err := UndoEditionFix(context.Background(), m, fixAct); !errors.Is(err, ErrEditionChanged) || len(m.calls) != 0 {
		t.Errorf("err %v calls %v, want ErrEditionChanged and nothing changed", err, m.calls)
	}
}

// Remove that meets a failure part way through putting an edition fix
// back keeps its log, and the retry finishes the undo.
func TestRemove_RetriesAPartlyUndoneEditionFix(t *testing.T) {
	a := newTestApp(t, nil)
	m := onTen()
	m.failNext["read 2 7"] = true
	a.removeHC = &moverRemover{fakeRemover: &fakeRemover{details: map[int64]*hardcover.UserBookDetails{200: {}}}, mover: m}
	act := fixAct
	seedActions(t, a, state.SyncAction{Kind: state.ActionPromoted, UserBookID: 200, PrevStatusID: hardcover.StatusWantToRead}, act)
	if err := confirmRemove(t, a, "B1"); err == nil {
		t.Fatal("first Remove succeeded")
	}
	if acts, _ := a.store.Actions("B1"); len(acts) != 2 {
		t.Fatalf("actions after the failure = %+v, want both kept", acts)
	}
	if err := confirmRemove(t, a, "B1"); err != nil {
		t.Fatal(err)
	}
	if *m.entry != 7 || m.readEdition(1) != 7 || m.readEdition(2) != 7 || m.readEdition(3) != 7 {
		t.Errorf("entry %d reads %d %d %d, want all on 7", *m.entry, m.readEdition(1), m.readEdition(2), m.readEdition(3))
	}
}

// moverRemover answers Remove's edition calls from a stateful mover.
type moverRemover struct {
	*fakeRemover
	mover *mover
}

func (r *moverRemover) EntryEditions(ctx context.Context, id int64) (*int64, []hardcover.ReadEdition, bool, error) {
	return r.mover.EntryEditions(ctx, id)
}
func (r *moverRemover) SetEntryEdition(ctx context.Context, id, edition int64) error {
	return r.mover.SetEntryEdition(ctx, id, edition)
}
func (r *moverRemover) SetReadEdition(ctx context.Context, id, edition int64) error {
	return r.mover.SetReadEdition(ctx, id, edition)
}
