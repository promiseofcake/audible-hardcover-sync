package sync

import (
	"context"
	"log/slog"
	"slices"

	"github.com/kbuechl/audible-hardcover-sync/internal/audible"
	"github.com/kbuechl/audible-hardcover-sync/internal/state"
)

// Sync modes (Preferences: "Which books sync?"). An empty mode is treated
// as ModeAll so callers that never set one keep today's behavior.
const (
	ModeAll           = "all"
	ModeSkipShared    = "skip_shared"
	ModeConfirmShared = "confirm_shared"
	ModeConfirmAll    = "confirm_all"
	// ModeConfirmUnsure holds own and shared books like ModeConfirmAll,
	// but an own book whose match is clean syncs without waiting.
	ModeConfirmUnsure = "confirm_unsure"
)

// Held reports whether an undecided book waits for the user's review under
// mode. It is the one definition of "waiting" used by the sync, the review
// notification, the Review filter and /api/status.
func Held(mode string, shared bool, d state.Decision) bool {
	if d != state.DecisionNone {
		return false
	}
	return mode == ModeConfirmAll || mode == ModeConfirmUnsure || (mode == ModeConfirmShared && shared)
}

// allowed reports whether the sync may write item to Hardcover. A per-book
// decision always beats the mode.
func allowed(mode string, item audible.LibraryItem, rb *state.ReviewBook) bool {
	d := decisionOf(rb)
	switch d {
	case state.DecisionSync:
		return true
	case state.DecisionNotWanted:
		return false
	}
	if Held(mode, item.Shared, d) {
		return false
	}
	return !(mode == ModeSkipShared && item.Shared)
}

func decisionOf(rb *state.ReviewBook) state.Decision {
	if rb == nil {
		return state.DecisionNone
	}
	return rb.Decision
}

// reviewStore is the part of the state store seeReviewBook needs.
type reviewStore interface {
	SeeReviewBook(state.ReviewBook) error
	ReviewBook(asin string) (*state.ReviewBook, error)
}

// seeReviewBook records item in the review list and returns its row (nil
// when the book is new to the list). ok is false, with the error logged,
// when the row could not be written or read: the decision is then unknown,
// so the caller must skip the book rather than treat it as undecided (it
// may be Not wanted).
func seeReviewBook(store reviewStore, item audible.LibraryItem, status state.Status) (rb *state.ReviewBook, ok bool) {
	err := store.SeeReviewBook(state.ReviewBook{
		ASIN: item.ASIN, Title: item.Title, Author: item.Author, CoverURL: item.CoverURL,
		Shared: item.Shared, Status: status, PercentComplete: item.PercentComplete,
	})
	if err != nil {
		slog.Error("record review book", "asin", item.ASIN, "error", err)
		return nil, false
	}
	rb, err = store.ReviewBook(item.ASIN)
	if err != nil {
		slog.Error("read review book", "asin", item.ASIN, "error", err)
		return nil, false
	}
	return rb, true
}

// markSynced gives an undecided book the Sync decision once it is on
// Hardcover, so a later mode change never holds it back. A decision made
// since rb was read is kept.
func markSynced(d Deps, item audible.LibraryItem, rb *state.ReviewBook) {
	if decisionOf(rb) != state.DecisionNone {
		return
	}
	if _, err := d.Store.ClaimSyncDecision(item.ASIN); err != nil {
		slog.Error("record sync decision", "asin", item.ASIN, "error", err)
	}
}

// recheckDecision reads the book's decision again just before the sync
// writes to Hardcover, since the user may have changed it while the book
// was looked up. A book let through as a clean match takes the Sync
// decision first, and only if it is still undecided. ok is false when the
// book must be left alone; errored says the decision couldn't be read.
func recheckDecision(d Deps, item audible.LibraryItem, clean bool) (ok, errored bool) {
	rb, err := d.Store.ReviewBook(item.ASIN)
	if err != nil {
		slog.Error("read review book", "asin", item.ASIN, "error", err)
		return false, true
	}
	if clean {
		cur, err := d.Store.ClaimSyncDecision(item.ASIN)
		if err != nil {
			slog.Error("record sync decision", "asin", item.ASIN, "error", err)
			return false, true
		}
		return cur == state.DecisionSync, false
	}
	return allowed(d.SyncMode, item, rb), false
}

// recordAction logs a Hardcover write for "Remove from Hardcover". A
// failure is only logged.
func recordAction(d Deps, a state.SyncAction) {
	if err := d.Store.RecordAction(a); err != nil {
		slog.Error("record sync action", "asin", a.ASIN, "kind", a.Kind, "error", err)
	}
}

// readIDs lists a user_book's reads; ok is false (and the error logged)
// when Hardcover could not be asked.
func readIDs(ctx context.Context, d Deps, item audible.LibraryItem, userBookID int64) ([]int64, bool) {
	ids, err := d.Hardcover.ReadIDs(ctx, userBookID)
	if err != nil {
		slog.Error("list hardcover reads", "asin", item.ASIN, "user_book_id", userBookID, "error", err)
		return nil, false
	}
	return ids, true
}

// createdSince returns the ids in after that are not in before.
func createdSince(before, after []int64) []int64 {
	var out []int64
	for _, id := range after {
		if !slices.Contains(before, id) {
			out = append(out, id)
		}
	}
	return out
}
