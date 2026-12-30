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
		// A book set to sync with no logged write can still be removed:
		// that deletes the user's own library entry, wherever Remove finds
		// it, or says the book isn't on their shelf.
		can = can || b.Decision == state.DecisionSync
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
	UserBookForBook(ctx context.Context, bookID int64) (hardcover.LibraryEntry, bool, error)
	FindBookByISBN(ctx context.Context, isbn, asin string) (hardcover.BookMatch, bool, error)
}

// ErrNotInLibrary means the book isn't in the user's Hardcover library,
// under any book it matches, so Remove has nothing to delete.
var ErrNotInLibrary = errors.New("this book isn't on your Hardcover shelf, so there's nothing to remove")

// ErrRemovePlanChanged means what Remove would do now differs from what
// the confirm dialog showed, or no plan was confirmed: nothing was deleted.
var ErrRemovePlanChanged = errors.New("what Remove would delete has changed since you looked: open Remove again")

// ErrAmbiguousEntry means the user's library has entries on more than one
// Hardcover book this audiobook may be, so Remove won't pick one.
var ErrAmbiguousEntry = errors.New("your Hardcover shelf has this audiobook under more than one book, so I didn't pick one: remove it on hardcover.app")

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
	// Unlogged is true when the sync logged no write for the book, so
	// Remove deletes the user's whole library entry, which the sync may
	// not have made.
	Unlogged bool
	// Target is the Hardcover book whose entry an unlogged Remove deletes.
	TargetTitle, TargetSlug string
	Token                   string
}

// removeKind is what a Remove does: undo the sync's logged writes, or
// delete the user's whole library entry when nothing was logged.
type removeKind string

const (
	removeUndo  removeKind = "undo"
	removeEntry removeKind = "entry"
)

// removePlan is what Remove would do for one book now. Its token binds a
// confirm to the plan the user was shown.
type removePlan struct {
	asin  string
	kind  removeKind
	acts  []state.SyncAction // removeUndo
	entry hardcover.LibraryEntry
}

func (p removePlan) token() string {
	h := sha256.New()
	fmt.Fprintf(h, "%s|%s|%d|%d", p.asin, p.kind, p.entry.ID, p.entry.BookID)
	for _, act := range p.acts {
		fmt.Fprintf(h, "|%d:%s:%d", act.ID, act.Kind, act.UserBookID)
	}
	return hex.EncodeToString(h.Sum(nil))[:24]
}

// planRemove works out, read-only, what Remove would do for asin. It
// checks the local record first: the book must be in the library and set
// to sync, so a removed (Not wanted) or unknown book is refused before
// anything on Hardcover is read or changed.
func (a *App) planRemove(ctx context.Context, hc hardcoverRemover, asin string) (removePlan, error) {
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
	if len(acts) > 0 {
		return removePlan{asin: asin, kind: removeUndo, acts: acts}, nil
	}
	entry, err := a.libraryEntry(ctx, hc, asin)
	if err != nil {
		return removePlan{}, err
	}
	return removePlan{asin: asin, kind: removeEntry, entry: entry}, nil
}

// libraryEntry finds the user's own library entry for asin, for Remove on
// a book the sync logged no write for. It looks, read-only, under the book
// the ASIN is synced to and the book Hardcover links the ASIN to, since
// Hardcover can merge or move books after the sync matched one. An edition
// record's book is only used when the book has no match, because after a
// manual re-match it can be stale. Entries on two different books are
// refused rather than guessed between.
func (a *App) libraryEntry(ctx context.Context, hc hardcoverRemover, asin string) (hardcover.LibraryEntry, error) {
	var candidates []int64
	add := func(id int64) {
		if id != 0 && !slices.Contains(candidates, id) {
			candidates = append(candidates, id)
		}
	}
	bs, err := a.store.Get(asin)
	if err != nil {
		return hardcover.LibraryEntry{}, err
	}
	if bs != nil && bs.HardcoverBookID != nil && !bs.Unmatched {
		add(*bs.HardcoverBookID)
	} else if rec, err := a.store.Edition(asin); err != nil {
		return hardcover.LibraryEntry{}, err
	} else if rec != nil {
		add(rec.BookID)
	}
	m, found, err := hc.FindBookByISBN(ctx, "", asin)
	if err != nil {
		return hardcover.LibraryEntry{}, err
	}
	if found {
		add(m.BookID)
	}
	var hits []hardcover.LibraryEntry
	for _, bookID := range candidates {
		e, ok, err := hc.UserBookForBook(ctx, bookID)
		if err != nil {
			return hardcover.LibraryEntry{}, err
		}
		if ok {
			hits = append(hits, e)
		}
	}
	switch len(hits) {
	case 0:
		return hardcover.LibraryEntry{}, ErrNotInLibrary
	case 1:
		return hits[0], nil
	}
	return hardcover.LibraryEntry{}, ErrAmbiguousEntry
}

// PreviewRemove describes what Remove(asin) would delete, with the token
// to confirm it.
func (a *App) PreviewRemove(ctx context.Context, asin string) (RemovePreview, error) {
	hc, err := a.remover()
	if err != nil {
		return RemovePreview{}, err
	}
	plan, err := a.planRemove(ctx, hc, asin)
	if err != nil {
		return RemovePreview{}, err
	}
	p := RemovePreview{Deletes: []string{}, AlsoDeletes: []string{}, Token: plan.token()}
	if plan.kind == removeEntry {
		d, err := hc.UserBookDetails(ctx, plan.entry.ID)
		if err != nil {
			return RemovePreview{}, err
		}
		if d == nil {
			return RemovePreview{}, ErrNotInLibrary
		}
		p.Unlogged, p.TargetTitle, p.TargetSlug = true, plan.entry.Title, plan.entry.Slug
		p.Deletes = append(p.Deletes, "the book from your Hardcover library")
		p.AlsoDeletes = entryData(d)
		return p, nil
	}
	var insert *state.SyncAction
	for i := len(plan.acts) - 1; i >= 0; i-- {
		switch plan.acts[i].Kind {
		case state.ActionReadStarted:
			p.Deletes = append(p.Deletes, "the re-listen read the sync started")
		case state.ActionPromoted:
			p.Deletes = append(p.Deletes, "the reads the sync added, and moves the book back to "+statusName(plan.acts[i].PrevStatusID))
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

// entryData lists everything on an entry the sync didn't log.
func entryData(d *hardcover.UserBookDetails) []string {
	out := []string{}
	if d.Rating != nil {
		out = append(out, fmt.Sprintf("your %s-star rating", strconv.FormatFloat(*d.Rating, 'f', -1, 64)))
	}
	if d.HasReview {
		out = append(out, "your review")
	}
	if d.HasNotes {
		out = append(out, "your private notes")
	}
	switch n := len(d.ReadIDs); {
	case n == 1:
		out = append(out, "its read, with its dates")
	case n > 1:
		out = append(out, fmt.Sprintf("its %d reads, with their dates", n))
	}
	return out
}

// Remove carries out the plan PreviewRemove showed, named by token, and
// nothing else: when the plan has changed it returns ErrRemovePlanChanged
// and changes nothing. A logged plan undoes the sync's writes, newest
// first; an unlogged one deletes the user's library entry. Either way the
// book's log and sync state are then forgotten and it is marked Not wanted,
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

	hc, err := a.remover()
	if err != nil {
		return err
	}
	plan, err := a.planRemove(ctx, hc, asin)
	if err != nil {
		return err
	}
	if token == "" || plan.token() != token {
		return ErrRemovePlanChanged
	}
	switch plan.kind {
	case removeUndo:
		for i := len(plan.acts) - 1; i >= 0; i-- {
			if err := undo(ctx, hc, plan.acts[i]); err != nil {
				return fmt.Errorf("remove %q from Hardcover: %w", asin, err)
			}
		}
	case removeEntry:
		if err := hc.DeleteUserBook(ctx, plan.entry.ID); err != nil {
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
	}
	return fmt.Errorf("unknown action kind %q", act.Kind)
}
