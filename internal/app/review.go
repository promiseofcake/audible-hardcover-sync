package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kbuechl/audible-hardcover-sync/internal/hardcover"

	"github.com/kbuechl/audible-hardcover-sync/internal/state"
	syncpkg "github.com/kbuechl/audible-hardcover-sync/internal/sync"
)

// Review list filters.
const (
	ReviewWaiting   = "waiting"
	ReviewSynced    = "synced"
	ReviewNotWanted = "not_wanted"
)

// ReviewItem is one book on the Review page.
type ReviewItem struct {
	ASIN            string
	Title, Author   string
	CoverURL        string
	Shared          bool
	Status          state.Status
	PercentComplete float64
	Decision        state.Decision
	CanRemove       bool // the sync has written this book to Hardcover
}

// ReviewBooks lists books for the Review page. filter is waiting, synced
// or not_wanted; q is a case-insensitive title substring.
func (a *App) ReviewBooks(filter, q string) ([]ReviewItem, error) {
	var books []state.ReviewBook
	var err error
	switch filter {
	case ReviewSynced:
		books, err = a.store.ListReview(state.DecisionSync)
	case ReviewNotWanted:
		books, err = a.store.ListReview(state.DecisionNotWanted)
	case ReviewWaiting:
		books, err = a.waitingBooks()
	default:
		return nil, fmt.Errorf("unknown review filter %q", filter)
	}
	if err != nil {
		return nil, err
	}
	q = strings.ToLower(strings.TrimSpace(q))
	items := make([]ReviewItem, 0, len(books))
	for _, b := range books {
		if q != "" && !strings.Contains(strings.ToLower(b.Title), q) {
			continue
		}
		can, err := a.store.HasActions(b.ASIN)
		if err != nil {
			return nil, err
		}
		items = append(items, ReviewItem{
			ASIN: b.ASIN, Title: b.Title, Author: b.Author, CoverURL: b.CoverURL,
			Shared: b.Shared, Status: b.Status, PercentComplete: b.PercentComplete,
			Decision: b.Decision, CanRemove: can,
		})
	}
	return items, nil
}

// waitingBooks returns the undecided books the current mode holds.
func (a *App) waitingBooks() ([]state.ReviewBook, error) {
	p, err := a.Preferences()
	if err != nil {
		return nil, err
	}
	undecided, err := a.store.ListReview(state.DecisionNone)
	if err != nil {
		return nil, err
	}
	var out []state.ReviewBook
	for _, b := range undecided {
		if syncpkg.Held(p.SyncMode, b.Shared, b.Decision) {
			out = append(out, b)
		}
	}
	return out, nil
}

// WaitingCount is the number of books waiting for the user's review.
func (a *App) WaitingCount() (int, error) {
	books, err := a.waitingBooks()
	return len(books), err
}

// SetReviewDecision records d for every ASIN. An unknown ASIN wraps
// state.ErrUnknownASIN and changes nothing.
func (a *App) SetReviewDecision(asins []string, d state.Decision) error {
	return a.store.SetDecision(asins, d)
}

// HiddenFromMatches returns the ASINs among asins that the Matches list
// should not show: Not wanted books, and books held under the current mode.
func (a *App) HiddenFromMatches(asins []string) (map[string]bool, error) {
	p, err := a.Preferences()
	if err != nil {
		return nil, err
	}
	hidden := map[string]bool{}
	for _, asin := range asins {
		rb, err := a.store.ReviewBook(asin)
		if err != nil {
			return nil, err
		}
		// A book with no row is undecided and not shared.
		shared, d := false, state.DecisionNone
		if rb != nil {
			shared, d = rb.Shared, rb.Decision
		}
		if d == state.DecisionNotWanted || syncpkg.Held(p.SyncMode, shared, d) {
			hidden[asin] = true
		}
	}
	return hidden, nil
}

// ErrNothingToRemove means the sync has logged no Hardcover write for the
// book, so there is nothing for Remove to undo.
var ErrNothingToRemove = errors.New("the sync has not added this book to Hardcover")

// hardcoverRemover is the part of the Hardcover client Remove uses.
type hardcoverRemover interface {
	UserBookDetails(ctx context.Context, userBookID int64) (*hardcover.UserBookDetails, error)
	DeleteUserBook(ctx context.Context, userBookID int64) error
	DeleteRead(ctx context.Context, readID int64) error
	UpdateUserBookStatus(ctx context.Context, userBookID int64, statusID int, rating *int, userDate *time.Time, editionID *int64) (hardcover.Entry, error)
	ClearReadFinishDate(ctx context.Context, readID int64) error
	EntryEditions(ctx context.Context, userBookID int64) (editionID *int64, reads []hardcover.ReadEdition, found bool, err error)
	SetEntryEdition(ctx context.Context, userBookID, editionID int64) error
	SetReadEdition(ctx context.Context, readID, editionID int64) error
}

// ErrRemovePlanChanged means what Remove would do now differs from what
// the confirm dialog showed, or no plan was confirmed: nothing was deleted.
var ErrRemovePlanChanged = errors.New("what Remove would delete has changed since you looked: open Remove again")

// ErrNotSyncing means the book isn't set to sync, so Remove doesn't apply
// (a book already removed is Not wanted).
var ErrNotSyncing = errors.New("this book isn't set to sync, so there's nothing to remove")

func (a *App) remover() (hardcoverRemover, error) {
	if a.removeHC != nil {
		return a.removeHC, nil
	}
	hc := a.Hardcover()
	if hc == nil {
		return nil, errors.New("connect Hardcover first")
	}
	return hc, nil
}

// RemovePreview tells the user what Remove will take off Hardcover:
// Deletes is what the sync wrote, AlsoDeletes is data the user added
// themselves that goes with it. Token names the plan it describes; Remove
// only acts on a matching token.
type RemovePreview struct {
	Deletes     []string
	AlsoDeletes []string
	Token       string
}

// removePlan is what Remove would do for one book now: undo these logged
// writes. Its token binds a confirm to the plan the user was shown.
type removePlan struct {
	asin string
	acts []state.SyncAction
}

func (p removePlan) token() string {
	h := sha256.New()
	fmt.Fprint(h, p.asin)
	for _, act := range p.acts {
		fmt.Fprintf(h, "|%d:%s:%d", act.ID, act.Kind, act.UserBookID)
	}
	return hex.EncodeToString(h.Sum(nil))[:24]
}

// planRemove works out what Remove would do for asin. It checks the local
// record before anything else: the book must be in the library, set to
// sync and have writes the sync logged. Remove only ever undoes the
// sync's own writes, so a book it never wrote, an unknown book, or one
// already removed (Not wanted, log cleared) is refused before Hardcover is
// read or changed.
func (a *App) planRemove(asin string) (removePlan, error) {
	rb, err := a.store.ReviewBook(asin)
	if err != nil {
		return removePlan{}, err
	}
	if rb == nil {
		return removePlan{}, fmt.Errorf("remove: %w %q", state.ErrUnknownASIN, asin)
	}
	if rb.Decision != state.DecisionSync {
		return removePlan{}, ErrNotSyncing
	}
	acts, err := a.store.Actions(asin)
	if err != nil {
		return removePlan{}, err
	}
	if len(acts) == 0 {
		return removePlan{}, ErrNothingToRemove
	}
	return removePlan{asin: asin, acts: acts}, nil
}

// PreviewRemove describes what Remove(asin) would delete, with the token
// to confirm it.
func (a *App) PreviewRemove(ctx context.Context, asin string) (RemovePreview, error) {
	plan, err := a.planRemove(asin)
	if err != nil {
		return RemovePreview{}, err
	}
	hc, err := a.remover()
	if err != nil {
		return RemovePreview{}, err
	}
	p := RemovePreview{Deletes: []string{}, AlsoDeletes: []string{}, Token: plan.token()}
	var insert *state.SyncAction
	for i := len(plan.acts) - 1; i >= 0; i-- {
		switch plan.acts[i].Kind {
		case state.ActionReadStarted:
			p.Deletes = append(p.Deletes, "the re-listen read the sync started")
		case state.ActionPromoted:
			p.Deletes = append(p.Deletes, "the reads the sync added, and moves the book back to "+statusName(plan.acts[i].PrevStatusID))
		case state.ActionEditionFixed:
			// A fix from an entry with no edition can't be put back, so
			// Remove doesn't promise to.
			if plan.acts[i].PrevEditionID != 0 {
				p.Deletes = append(p.Deletes, "the edition change Fix editions made, putting the book back on its earlier edition")
			}
		case state.ActionInserted:
			insert = &plan.acts[i]
		}
	}
	// Only deleting the whole entry takes the user's own data with it.
	if insert == nil {
		return p, nil
	}
	d, err := hc.UserBookDetails(ctx, insert.UserBookID)
	if err != nil || d == nil {
		return p, err // nil, nil: the entry is already gone
	}
	// The insert is the oldest action, so it is listed last.
	p.Deletes = append(p.Deletes, "the book from your Hardcover library")
	p.AlsoDeletes = userData(plan.acts, d)
	return p, nil
}

// userData lists what on the entry d the logged actions did not write.
func userData(acts []state.SyncAction, d *hardcover.UserBookDetails) []string {
	out := []string{}
	var sent *int
	ours := map[int64]bool{}
	for _, act := range acts {
		if act.Rating != nil {
			sent = act.Rating
		}
		if act.ReadID != 0 {
			ours[act.ReadID] = true
		}
		for _, id := range act.CreatedReadIDs {
			ours[id] = true
		}
	}
	if d.Rating != nil && (sent == nil || float64(*sent) != *d.Rating) {
		out = append(out, fmt.Sprintf("your %s-star rating", strconv.FormatFloat(*d.Rating, 'f', -1, 64)))
	}
	if d.HasReview {
		out = append(out, "your review")
	}
	if d.HasNotes {
		out = append(out, "your private notes")
	}
	n := 0
	for _, id := range d.ReadIDs {
		if !ours[id] {
			n++
		}
	}
	switch {
	case n == 1:
		out = append(out, "1 read you added")
	case n > 1:
		out = append(out, fmt.Sprintf("%d reads you added", n))
	}
	return out
}

// Remove carries out the plan PreviewRemove showed, named by token, and
// nothing else: when the plan has changed it returns ErrRemovePlanChanged
// and changes nothing. It undoes the sync's logged writes, newest first,
// then forgets the log and the book's sync state and marks it Not wanted,
// so a second Remove is refused instead of doing more. When a sync is
// running, it waits up to 20s for it to finish first. Rows already gone on
// Hardcover count as removed. A Hardcover error stops the walk and keeps
// the log and decision, so Remove can be retried.
func (a *App) Remove(ctx context.Context, asin, token string) error {
	// A running sync may write this book's entry, so wait a little for it
	// to end rather than racing it; the web request can't wait long.
	if err := a.waitForSyncUpTo(ctx, maxRequestSyncWait); err != nil {
		return err
	}
	defer a.running.Unlock()

	plan, err := a.planRemove(asin)
	if err != nil {
		return err
	}
	if token == "" || plan.token() != token {
		return ErrRemovePlanChanged
	}
	hc, err := a.remover()
	if err != nil {
		return err
	}
	for i := len(plan.acts) - 1; i >= 0; i-- {
		if err := undo(ctx, hc, plan.acts[i]); err != nil {
			return fmt.Errorf("remove %q from Hardcover: %w", asin, err)
		}
	}
	if err := a.store.ClearActions(asin); err != nil {
		return err
	}
	// Without its sync state the book counts as new, so turning it back
	// to Sync adds it again instead of looking unchanged.
	if err := a.store.Forget(asin); err != nil {
		return err
	}
	return a.store.SetDecision([]string{asin}, state.DecisionNotWanted)
}

// statusName is the shelf name Remove moves a promoted book back to.
func statusName(statusID int) string {
	if statusID == hardcover.StatusCurrentlyReading {
		return "Currently Reading"
	}
	return "Want to Read"
}

// editionToRestore is the edition the entry had before the promotion act
// switched it to the audiobook. It is nil, leaving the edition as it is,
// when nothing was switched, there was none before, or the user has picked
// another edition since.
func editionToRestore(act state.SyncAction, d *hardcover.UserBookDetails) *int64 {
	if act.SetEditionID == 0 || act.PrevEditionID == 0 || d.EditionID == nil || *d.EditionID != act.SetEditionID {
		return nil
	}
	return &act.PrevEditionID
}

// undo reverses one logged write.
func undo(ctx context.Context, hc hardcoverRemover, act state.SyncAction) error {
	switch act.Kind {
	case state.ActionReadStarted:
		return hc.DeleteRead(ctx, act.ReadID)
	case state.ActionInserted:
		return hc.DeleteUserBook(ctx, act.UserBookID)
	case state.ActionPromoted:
		// Only reads the promotion created; the user's own reads stay.
		for _, id := range act.CreatedReadIDs {
			if err := hc.DeleteRead(ctx, id); err != nil {
				return err
			}
		}
		d, err := hc.UserBookDetails(ctx, act.UserBookID)
		if err != nil || d == nil {
			return err // nil, nil: the entry is gone, nothing to move back
		}
		if _, err := hc.UpdateUserBookStatus(ctx, act.UserBookID, act.PrevStatusID, nil, nil, editionToRestore(act, d)); err != nil {
			return err
		}
		// The move finished the user's open read in place: reopen it.
		if act.ReadID != 0 && slices.Contains(d.ReadIDs, act.ReadID) {
			return hc.ClearReadFinishDate(ctx, act.ReadID)
		}
		return nil
	case state.ActionEditionFixed:
		// An edition the user picked since stays; the rest still goes.
		if err := UndoEditionFix(ctx, hc, act); !errors.Is(err, ErrEditionChanged) {
			return err
		}
		return nil
	}
	return fmt.Errorf("unknown action kind %q", act.Kind)
}

// EditionMover is the part of the Hardcover client that reads and sets a
// library entry's edition and its reads' editions.
type EditionMover interface {
	EntryEditions(ctx context.Context, userBookID int64) (editionID *int64, reads []hardcover.ReadEdition, found bool, err error)
	SetEntryEdition(ctx context.Context, userBookID, editionID int64) error
	SetReadEdition(ctx context.Context, readID, editionID int64) error
}

// ErrEditionChanged means the entry is no longer on the edition Fix
// editions set, so putting it back was left alone.
var ErrEditionChanged = errors.New("its edition was changed on Hardcover since the move, so it was left as is")

// UndoEditionFix moves an entry Fix editions moved back to its earlier
// edition, with the reads it moved. The reads go back first and the entry
// last, so the entry stays on the audiobook edition until every read is
// back: an undo that stops part way (an error, a restart) is finished by
// running it again, and an entry found on its earlier edition means the
// undo got that far, or the user put it back themselves, and either way
// the moved reads still on the audiobook edition follow it. Only reads the
// fix moved, still on the edition it set, are touched: a read the user has
// moved since stays where they put it. An entry that is gone is left alone
// (nil); one the user has put on a third edition returns ErrEditionChanged
// with nothing changed.
func UndoEditionFix(ctx context.Context, hc EditionMover, act state.SyncAction) error {
	if act.PrevEditionID == 0 {
		return nil // there was no edition before
	}
	ed, reads, found, err := hc.EntryEditions(ctx, act.UserBookID)
	if err != nil || !found {
		return err
	}
	onSet := ed != nil && *ed == act.SetEditionID
	onPrev := ed != nil && *ed == act.PrevEditionID
	if !onSet && !onPrev {
		return ErrEditionChanged
	}
	for _, r := range reads {
		if slices.Contains(act.MovedReadIDs, r.ID) && r.EditionID != nil && *r.EditionID == act.SetEditionID {
			if err := hc.SetReadEdition(ctx, r.ID, act.PrevEditionID); err != nil {
				return err
			}
		}
	}
	if onSet {
		return hc.SetEntryEdition(ctx, act.UserBookID, act.PrevEditionID)
	}
	return nil
}
