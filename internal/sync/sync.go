// internal/sync/sync.go
package sync

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/kbuechl/audible-hardcover-sync/internal/audible"
	"github.com/kbuechl/audible-hardcover-sync/internal/hardcover"
	"github.com/kbuechl/audible-hardcover-sync/internal/matcher"
	"github.com/kbuechl/audible-hardcover-sync/internal/state"
)

// AudibleClient is the subset of the audible package's client needed to
// run a sync pass, narrowed so this package can be tested against a fake.
type AudibleClient interface {
	FetchLibrary(ctx context.Context) ([]audible.LibraryItem, error)
}

// HardcoverClient is the subset of the hardcover package's client needed to
// run a sync pass, narrowed so this package can be tested against a fake.
type HardcoverClient interface {
	FindBookByISBN(ctx context.Context, isbn, asin string) (hardcover.BookMatch, bool, error)
	FindDefaultEdition(ctx context.Context, bookID int64) (hardcover.BookMatch, error)
	FindAudioEdition(ctx context.Context, bookID int64) (*int64, error)
	SearchBooks(ctx context.Context, query string, perPage int) ([]hardcover.SearchResult, error)
	FetchUserBooks(ctx context.Context) (map[int64]hardcover.UserBook, error)
	InsertUserBook(ctx context.Context, bookID int64, statusID int, rating *int, userDate *time.Time, editionID *int64) (hardcover.Entry, error)
	SetReadProgress(ctx context.Context, userBookID int64, percent float64, runtimeSeconds int) (written bool, err error)
	StartRead(ctx context.Context, userBookID int64, startedAt time.Time, p hardcover.Progress) (int64, error)
	UpdateReadProgress(ctx context.Context, readID int64, p hardcover.Progress) error
	FinishRead(ctx context.Context, readID int64, finishedAt time.Time) error
	ClearFinishDate(ctx context.Context, userBookID int64) error
	ClearReadFinishDate(ctx context.Context, readID int64) error
	SetReadDates(ctx context.Context, readID int64, startedAt, finishedAt *time.Time) error
	UpdateUserBookStatus(ctx context.Context, userBookID int64, statusID int, rating *int, userDate *time.Time, editionID *int64) (hardcover.Entry, error)
	ReadIDs(ctx context.Context, userBookID int64) ([]int64, error)
	ReadDatesFor(ctx context.Context, readIDs []int64) (map[int64]hardcover.ReadDates, error)
	SetReadDateStrings(ctx context.Context, readID int64, startedAt, finishedAt string) error
}

// Notifier delivers a notification for library items that could not be
// matched to a Hardcover book via ISBN. internal/notify implements this
// for real; sync.Run only depends on the interface shape.
type Notifier interface {
	NotifyUnmatched(ctx context.Context, items []state.BookState) error
	// Configured reports whether a message could be delivered at all.
	Configured() bool
	// NotifyReview says count books are waiting for the user's review.
	NotifyReview(ctx context.Context, count int) error
	// NotifyFinished asks the user to rate books they finished. It fails
	// only when no service accepted the message; attempted then says
	// whether any service was actually sent it.
	NotifyFinished(ctx context.Context, books []state.FinishedBook) (attempted bool, err error)
}

// Deps bundles Run's dependencies so they can be swapped for fakes in tests.
type Deps struct {
	Audible   AudibleClient
	Hardcover HardcoverClient
	Store     *state.Store
	Notifier  Notifier
	// MatchConfidence is the minimum matcher.BestMatch score (0.0-1.0)
	// required to auto-accept a fuzzy title/author match when ISBN
	// resolution fails, and to write it to the user's Hardcover library
	// unattended. Lower values (e.g. the "loose" preset, 0.55) trade
	// recall for a real, if modest, false-positive risk on unrelated
	// short/common-word titles — see internal/matcher's confidence
	// scoring docs. This is a deliberate per-user choice; the default
	// ("strict", 0.95) is nowhere near that risk zone.
	MatchConfidence float64
	// SyncMode decides which undecided books sync (ModeAll and friends);
	// empty behaves as ModeAll.
	SyncMode string
	// FinishedNotify queues a message for each book the sync marks finished
	// on Hardcover; NotifyFinished sends it.
	FinishedNotify bool

	// Per-sync budgets for optional requests, set by Run: edition lookups
	// for unchanged books and refreshes of old records (maxEditionLookups),
	// and title-only searches after a title-and-author search found books
	// but no match (maxExtraSearches).
	lookupBudget *int
	searchBudget *int
	// cleanPick is the held books "Confirm unsure books" looks up this
	// sync, at most maxCleanChecks, longest unchecked first.
	cleanPick map[string]bool
}

// spend takes one from budget, reporting whether any was left. A nil
// budget is unlimited.
func spend(budget *int) bool {
	if budget == nil {
		return true
	}
	if *budget <= 0 {
		return false
	}
	*budget--
	return true
}

// Result summarizes the outcome of a sync pass.
type Result struct {
	Synced    int
	Unchanged int
	Unmatched int
	Errored   int
	Waiting   int // held for the user's review
	Skipped   int // Not wanted, or shared under skip_shared
}

// Run performs one sync pass: for each Audible library item, it computes
// the desired Hardcover status, diffs it against stored state, resolves a
// Hardcover book ID (reuse of a previously resolved cached ID, ISBN-exact
// match, or a confidence-scored fuzzy fallback when ISBN matching produces
// nothing), upserts the Hardcover reading status, and persists the new
// state. Items that cannot be matched are marked unmatched and, if not
// already notified, batched into a single notification at the end of the
// pass. A per-book failure increments Result.Errored and is logged, but
// never fails the run — only a failure to fetch the Audible library at all,
// or Hardcover's daily request quota running out, returns a non-nil error.
func Run(ctx context.Context, d Deps) (Result, error) {
	var result Result
	// A sync runs unattended: pace its Hardcover requests steadily below
	// the rate limit instead of in bursts.
	ctx = hardcover.WithBackground(ctx)

	if !finishedOn(d) {
		if err := clearFinished(d.Store); err != nil {
			slog.Error("clear finished messages", "error", err)
		}
	}

	items, err := d.Audible.FetchLibrary(ctx)
	if err != nil {
		return result, err
	}

	// Fetch all of the user's existing Hardcover library entries in one
	// query so we can check status in memory — avoiding a per-book
	// FindUserBook query for every item, and enabling the "never
	// downgrade" rule (a book already marked Read on Hardcover is never
	// downgraded to Currently Reading just because the Audible audiobook
	// is still in progress).
	userBooks, err := d.Hardcover.FetchUserBooks(ctx)
	if err != nil {
		return result, fmt.Errorf("fetch hardcover user books: %w", err)
	}

	retryPendingDates(ctx, d)

	var newlyUnmatched []state.BookState
	lookups, searches := maxEditionLookups, maxExtraSearches
	d.lookupBudget, d.searchBudget = &lookups, &searches
	if d.SyncMode == ModeConfirmUnsure {
		if d.cleanPick, err = pickCleanChecks(d.Store, items); err != nil {
			slog.Error("choose books to check for a clean match", "error", err)
		}
	}

	for _, item := range items {
		status, statusID, ok := desiredStatus(item)
		if !ok {
			continue // not started yet — nothing to sync
		}

		prior, err := d.Store.Get(item.ASIN)
		if err != nil {
			slog.Error("read prior state", "asin", item.ASIN, "error", err)
			result.Errored++
			continue
		}

		// Every book the sync would act on is listed for review, and held
		// or skipped books get no Hardcover writes at all.
		rb, ok := seeReviewBook(d.Store, item, status)
		if !ok {
			result.Errored++ // decision unknown: no Hardcover writes
			continue
		}
		var preResolved *hardcover.BookMatch
		if !allowed(d.SyncMode, item, rb) {
			held := Held(d.SyncMode, item.Shared, decisionOf(rb))
			if held {
				// Under "Confirm unsure books" a clean match doesn't
				// wait: only the books that need the user are held.
				m, isClean, err := cleanMatch(ctx, d, item, prior)
				if errors.Is(err, hardcover.ErrDailyQuotaExhausted) {
					return result, err
				}
				if isClean {
					preResolved = &m
					held = false
				}
			}
			if preResolved == nil {
				if held {
					result.Waiting++
				} else {
					result.Skipped++
				}
				continue
			}
		}

		if prior != nil && !prior.Unmatched && prior.Status == status && !progressedSince(item, status, prior) {
			if prior.HardcoverBookID != nil {
				markSynced(d, item, rb)
				if err := backfillEdition(ctx, d, item, *prior.HardcoverBookID); errors.Is(err, hardcover.ErrDailyQuotaExhausted) {
					return result, err
				}
			}
			result.Unchanged++
			continue
		}

		var resolved hardcover.BookMatch
		var resolvedErr error
		if preResolved != nil {
			resolved = *preResolved
		} else {
			resolved, resolvedErr = resolveBookID(ctx, d, item, prior)
		}
		if resolvedErr != nil {
			slog.Error("resolve hardcover book id", "asin", item.ASIN, "error", resolvedErr)
			result.Errored++
			if errors.Is(resolvedErr, hardcover.ErrDailyQuotaExhausted) {
				return result, resolvedErr
			}
			continue
		}
		if resolved.BookID == 0 {
			bs := state.BookState{
				ASIN:              item.ASIN,
				Title:             item.Title,
				Author:            item.Author,
				Status:            status,
				PercentComplete:   item.PercentComplete,
				Unmatched:         true,
				NotifiedUnmatched: prior != nil && prior.NotifiedUnmatched,
				CoverURL:          item.CoverURL,
			}
			if err := d.Store.Upsert(bs); err != nil {
				slog.Error("persist unmatched state", "asin", item.ASIN, "error", err)
				result.Errored++
				continue
			}
			result.Unmatched++
			if !bs.NotifiedUnmatched {
				newlyUnmatched = append(newlyUnmatched, bs)
			}
			continue
		}

		bookID := resolved.BookID

		// The lookups above can take a while: go by the decision as it
		// stands now, not as it was when the book was first read.
		if ok, errored := recheckDecision(d, item, preResolved != nil); !ok {
			if errored {
				result.Errored++
			} else {
				result.Skipped++
			}
			continue
		}

		// If the book is already in the user's Hardcover library (any
		// status), never change its status, rating or dates. This means a
		// book read in print and marked Read on Hardcover won't be
		// downgraded when the audiobook is in-progress on Audible, a
		// manually-set rating won't be overwritten, and a manually-set
		// finish date won't be clobbered. The exceptions are listening
		// progress on a Currently Reading book, which only moves forward,
		// and re-listens, which add a new read (see syncExisting).
		if existing, hasExisting := userBooks[bookID]; hasExisting {
			markSynced(d, item, rb)
			if syncExisting(ctx, d, item, status, existing, prior, bookID) {
				result.Synced++
				// The only write for a book finished on Audible is the
				// finish itself. Only a promotion sends Audible's rating.
				if status == state.StatusFinished {
					ratingSent := existing.StatusID == hardcover.StatusWantToRead && item.Rating != nil
					queueFinished(d, item, prior, existing.Rated || ratingSent, existing.Slug)
				}
			} else {
				result.Unchanged++
			}
			continue
		}

		// userDate is the finished-listening date from Audible, passed to
		// Hardcover as user_date (the "end date" in the reading log).
		// Only set for finished books — in-progress books have no end date.
		var userDate *time.Time
		if status == state.StatusFinished {
			userDate = item.FinishedAt
		}

		// New book — insert it with status, edition, date, and rating.
		entry, err := d.Hardcover.InsertUserBook(ctx, bookID, statusID, item.Rating, userDate, resolved.EditionID)
		if err != nil {
			slog.Error("insert hardcover user_book", "asin", item.ASIN, "book_id", bookID, "error", err)
			result.Errored++
			if errors.Is(err, hardcover.ErrDailyQuotaExhausted) {
				return result, err
			}
			continue
		}

		slog.Info("added book to hardcover", "title", item.Title, "book_id", bookID, "status", status)
		markSynced(d, item, rb)
		if status == state.StatusFinished {
			queueFinished(d, item, prior, item.Rating != nil, entry.Slug)
		}

		// Hardcover dates the read it adds for a Read book with the day of
		// the insert. The dates go on that read itself, from the insert's
		// response (a lookup can still miss it): no start, since Audible
		// doesn't say when listening began, and Audible's finish date, or
		// none when Audible has none (e.g. "mark as finished" partway
		// through). Never the sync day. A failure is saved, and the next
		// sync tries again; so is a read the response didn't list.
		if status == state.StatusFinished {
			want := state.PendingReadDates{ASIN: item.ASIN, UserBookID: entry.ID, Finished: dateText(userDate)}
			var err error
			switch readID := newestRead(entry.ReadIDs()); {
			case readID != 0:
				want.ReadID = readID
				err = d.Hardcover.SetReadDates(ctx, readID, nil, userDate)
			case userDate == nil:
				err = d.Hardcover.ClearFinishDate(ctx, entry.ID)
			default:
				err = errors.New("the new entry's read wasn't listed")
			}
			if err != nil {
				slog.Error("set hardcover read dates", "asin", item.ASIN, "book_id", bookID, "error", err)
				savePendingDates(d, want, err)
			}
		}

		// The book itself is on Hardcover now, so a progress failure is
		// only logged. Recording 0% makes the next sync retry the push.
		recordedPercent := item.PercentComplete
		if status == state.StatusInProgress {
			if err := setEntryProgress(ctx, d, item, entry); err != nil {
				slog.Error("set hardcover progress", "asin", item.ASIN, "book_id", bookID, "error", err)
				recordedPercent = 0
			}
		}

		// Every read the insert returned was made by this sync. A read
		// SetReadProgress adds later is not claimed: Remove deletes the
		// whole entry anyway, so at worst its preview over-counts.
		recordAction(d, state.SyncAction{
			ASIN: item.ASIN, Kind: state.ActionInserted, UserBookID: entry.ID,
			Rating: item.Rating, CreatedReadIDs: entry.ReadIDs(),
		})

		if err := d.Store.Upsert(state.BookState{
			ASIN:            item.ASIN,
			Status:          status,
			PercentComplete: recordedPercent,
			HardcoverBookID: &bookID,
		}); err != nil {
			slog.Error("persist synced state", "asin", item.ASIN, "error", err)
			result.Errored++
			continue
		}
		result.Synced++
	}

	if len(newlyUnmatched) > 0 {
		if err := d.Notifier.NotifyUnmatched(ctx, newlyUnmatched); err != nil {
			slog.Error("send unmatched notification", "error", err)
		} else {
			for _, bs := range newlyUnmatched {
				if err := d.Store.MarkNotified(bs.ASIN); err != nil {
					slog.Error("mark notified", "asin", bs.ASIN, "error", err)
				}
			}
		}
	}

	return result, nil
}

func desiredStatus(item audible.LibraryItem) (status state.Status, statusID int, ok bool) {
	switch {
	case CompletedListen(item):
		return state.StatusFinished, hardcover.StatusRead, true
	case item.PercentComplete > 0:
		return state.StatusInProgress, hardcover.StatusCurrentlyReading, true
	default:
		return state.StatusNotStarted, 0, false
	}
}

// resolveBookID returns a zero hardcover.BookMatch (with no error) when the
// item cannot be matched and should be routed to the unmatched flow —
// never an error in that case. Every match is recorded with its edition
// (see state.EditionRecord), so later syncs reuse it and the Needs you page
// can offer Hardcover's Audible import for books whose audiobook edition
// isn't linked to the ASIN.
func resolveBookID(ctx context.Context, d Deps, item audible.LibraryItem, prior *state.BookState) (hardcover.BookMatch, error) {
	if prior != nil && prior.HardcoverBookID != nil {
		return resolveCached(ctx, d, item, *prior.HardcoverBookID)
	}
	match, err := resolveNew(ctx, d, item)
	if err == nil && match.BookID != 0 {
		recordEdition(d, item, match)
	}
	return match, err
}

// resolveCached returns the book a previous sync or the user matched,
// with its recorded edition. A book matched before editions were recorded,
// or matched by hand, has its edition looked up once: by ISBN or ASIN when
// that finds the same book, else from the book's defaults. A record whose
// audiobook isn't linked to the ASIN is looked up again once it is older
// than editionRefreshAge, within the sync's lookup budget, since
// Hardcover's catalog changes. A failed lookup is only logged, and the
// book is used with the edition it had.
func resolveCached(ctx context.Context, d Deps, item audible.LibraryItem, bookID int64) (hardcover.BookMatch, error) {
	rec, err := d.Store.Edition(item.ASIN)
	if err != nil {
		slog.Error("read edition record", "asin", item.ASIN, "error", err)
		return hardcover.BookMatch{BookID: bookID}, nil
	}
	known := hardcover.BookMatch{BookID: bookID}
	if rec != nil && rec.BookID == bookID {
		known = hardcover.BookMatch{
			BookID: bookID, EditionID: rec.EditionID, Audiobook: rec.Audiobook,
			ASINLinked: rec.ASINLinked, Slug: rec.Slug,
		}
		if !needsRefresh(rec) || !spend(d.lookupBudget) {
			return known, nil
		}
	}

	match, found, err := lookupIdentifiers(ctx, d, item)
	if err == nil && (!found || match.BookID != bookID) {
		match, err = d.Hardcover.FindDefaultEdition(ctx, bookID)
		match.BookID = bookID
	}
	if err != nil {
		if errors.Is(err, hardcover.ErrDailyQuotaExhausted) {
			return hardcover.BookMatch{}, err
		}
		slog.Error("look up edition of matched book", "asin", item.ASIN, "book_id", bookID, "error", err)
		return known, nil
	}
	if rec != nil && rec.BookID == bookID && rec.Imported && rec.EditionID != nil && !match.ASINLinked {
		// The user imported this audiobook edition. A default edition is
		// weaker evidence than that, so keep the imported one and only
		// note that it was checked.
		if err := d.Store.SetEdition(*rec); err != nil {
			slog.Error("record edition", "asin", item.ASIN, "error", err)
		}
		return known, nil
	}
	recordEdition(d, item, match)
	return match, nil
}

// editionRefreshAge is how old a record of an audiobook that isn't linked
// to the ASIN gets before the sync looks again.
const editionRefreshAge = 7 * 24 * time.Hour

func needsRefresh(rec *state.EditionRecord) bool {
	return !rec.ASINLinked && time.Since(rec.UpdatedAt) > editionRefreshAge
}

// CleanScore is the fuzzy match score of a clean match: the Strict match
// confidence.
const CleanScore = 0.95

// maxCleanChecks caps how many held books a sync looks up to see whether
// they match cleanly; the rest wait for a later sync.
const maxCleanChecks = 25

// pickCleanChecks chooses the held books this sync looks up for a clean
// match: books new to the review list first, then the ones looked at
// longest ago, so books that never match can't keep later ones from a
// turn.
func pickCleanChecks(store *state.Store, items []audible.LibraryItem) (map[string]bool, error) {
	checked, err := store.CleanCheckTimes()
	if err != nil {
		return nil, err
	}
	type cand struct {
		asin string
		at   time.Time
	}
	var cands []cand
	for _, item := range items {
		if item.Shared {
			continue
		}
		if _, _, ok := desiredStatus(item); !ok {
			continue
		}
		at, known := checked[item.ASIN]
		if !known {
			// Decided books aren't in checked; skip them, but a book new
			// to the list has no row yet and goes first.
			if rb, err := store.ReviewBook(item.ASIN); err != nil {
				return nil, err
			} else if rb != nil {
				continue
			}
		}
		cands = append(cands, cand{item.ASIN, at})
	}
	sort.SliceStable(cands, func(i, j int) bool { return cands[i].at.Before(cands[j].at) })
	pick := map[string]bool{}
	for i := 0; i < len(cands) && i < maxCleanChecks; i++ {
		pick[cands[i].asin] = true
	}
	return pick, nil
}

// cleanMatch looks up a book held by "Confirm unsure books" (shared books
// stay held) and reports whether it matches cleanly: an audiobook edition
// found by an identifier (the ASIN, its Audible link or the ISBN), or by a
// Strict title and author match.
// Lookups only read, and come out of a budget.
func cleanMatch(ctx context.Context, d Deps, item audible.LibraryItem, prior *state.BookState) (hardcover.BookMatch, bool, error) {
	if d.SyncMode != ModeConfirmUnsure || item.Shared || !d.cleanPick[item.ASIN] {
		return hardcover.BookMatch{}, false, nil
	}
	m, err := resolveBookID(ctx, d, item, prior)
	if err == nil || !errors.Is(err, hardcover.ErrDailyQuotaExhausted) {
		if merr := d.Store.MarkCleanChecked(item.ASIN, time.Now()); merr != nil {
			slog.Error("record clean check", "asin", item.ASIN, "error", merr)
		}
	}
	if err != nil {
		if !errors.Is(err, hardcover.ErrDailyQuotaExhausted) {
			slog.Error("check for a clean match", "asin", item.ASIN, "error", err)
		}
		return hardcover.BookMatch{}, false, err
	}
	// An earlier match alone doesn't count: it may have been a loose one.
	clean := m.BookID != 0 && m.Audiobook && !m.EditionUnknown && (m.Exact || m.ASINLinked || m.Score >= CleanScore)
	return m, clean, nil
}

// maxEditionLookups caps how many optional edition lookups a sync makes:
// for unchanged books that have no record yet, and to refresh old
// unlinked records. A large library synced before editions were recorded
// fills in over a few syncs instead of spending its request quota at once.
const maxEditionLookups = 10

// maxExtraSearches caps how many title-only searches a sync makes after
// a title-and-author search found books but no match.
const maxExtraSearches = 25

// backfillEdition records the edition of an unchanged, already matched
// book that has no record yet, or refreshes an old unlinked one, within
// the sync's lookup budget, so the Needs you page lists it. Errors other
// than the quota running out are logged by resolveCached and dropped.
func backfillEdition(ctx context.Context, d Deps, item audible.LibraryItem, bookID int64) error {
	rec, err := d.Store.Edition(item.ASIN)
	if err != nil {
		return nil
	}
	if rec == nil || rec.BookID != bookID {
		if !spend(d.lookupBudget) {
			return nil
		}
		// Without a current record resolveCached always looks up.
	}
	_, err = resolveCached(ctx, d, item, bookID)
	return err
}

func recordEdition(d Deps, item audible.LibraryItem, m hardcover.BookMatch) {
	if m.EditionUnknown {
		return // the lookup failed: a later sync looks again
	}
	err := d.Store.SetEdition(state.EditionRecord{
		ASIN: item.ASIN, BookID: m.BookID, EditionID: m.EditionID,
		Audiobook: m.Audiobook, ASINLinked: m.ASINLinked, Slug: m.Slug,
		Title: item.Title, Author: item.Author, CoverURL: item.CoverURL,
	})
	if err != nil {
		slog.Error("record edition", "asin", item.ASIN, "error", err)
	}
}

// lookupIdentifiers matches item exactly by ISBN and/or ASIN. Most
// Audible items have only an ASIN, which Hardcover keeps on editions and
// on its Audible links.
func lookupIdentifiers(ctx context.Context, d Deps, item audible.LibraryItem) (hardcover.BookMatch, bool, error) {
	isbn, _ := matcher.BestISBN(matcher.AudibleItem{ASIN: item.ASIN, ISBN13: item.ISBN13, ISBN10: item.ISBN10})
	if isbn == "" && item.ASIN == "" {
		return hardcover.BookMatch{}, false, nil
	}
	// FindBookByISBN returns book_id AND edition_id (preferred audio)
	// in a single query — no separate FindDefaultEdition call needed.
	return d.Hardcover.FindBookByISBN(ctx, isbn, item.ASIN)
}

func resolveNew(ctx context.Context, d Deps, item audible.LibraryItem) (hardcover.BookMatch, error) {
	match, found, err := lookupIdentifiers(ctx, d, item)
	if err != nil {
		return hardcover.BookMatch{}, err
	}
	if found {
		return match, nil
	}

	// Neither identifier is in Hardcover's catalog — try a
	// confidence-scored fuzzy fallback before giving up to the manual-match
	// path.
	return resolveByFuzzyMatch(ctx, d, item)
}

// fuzzyQueries are the searches resolveByFuzzyMatch tries in order: title
// and author first, since Hardcover's search weighs author names, so a
// common title by the right author ranks above namesakes; then the title
// alone, for books whose author Hardcover spells differently.
func fuzzyQueries(item audible.LibraryItem) []string {
	title := strings.TrimSpace(item.Title)
	author := strings.TrimSpace(item.Author)
	if author == "" {
		return []string{title}
	}
	return []string{title + " " + author, title}
}

// resolveByFuzzyMatch searches Hardcover by title and author and, if the
// best-scoring candidate clears d.MatchConfidence, returns its book ID.
// Returns a zero hardcover.BookMatch (with no error) whenever there's no
// confident match, routing the item to the unmatched/manual-match flow
// exactly like a failed ISBN lookup. A matched book gets the edition from
// its defaults, audiobook first. It isn't ASIN-linked: the ASIN lookup
// already failed.
func resolveByFuzzyMatch(ctx context.Context, d Deps, item audible.LibraryItem) (hardcover.BookMatch, error) {
	searchedBooks := false
	for i, q := range fuzzyQueries(item) {
		if i > 0 && searchedBooks && !spend(d.searchBudget) {
			return hardcover.BookMatch{}, nil
		}
		results, err := d.Hardcover.SearchBooks(ctx, q, 10)
		if err != nil {
			return hardcover.BookMatch{}, err
		}
		if len(results) == 0 {
			continue // nothing for title and author: try the title alone
		}
		searchedBooks = true

		candidates := make([]matcher.CandidateInfo, len(results))
		for i, r := range results {
			author := ""
			if len(r.AuthorNames) > 0 {
				author = r.AuthorNames[0]
			}
			candidates[i] = matcher.CandidateInfo{Title: r.Title, Author: author, Authors: r.AuthorNames}
		}

		idx, score, ok := matcher.BestMatch(item.Title, item.Author, candidates)
		if !ok || score < d.MatchConfidence {
			// The title alone may still find it (an author spelled
			// another way). Unmatched books are searched again every
			// sync, so that second search comes out of a budget.
			continue
		}

		bookID := results[idx].ID
		match, err := d.Hardcover.FindDefaultEdition(ctx, bookID)
		if err != nil {
			if errors.Is(err, hardcover.ErrDailyQuotaExhausted) {
				return hardcover.BookMatch{}, err
			}
			slog.Error("find default edition", "asin", item.ASIN, "book_id", bookID, "error", err)
			match = hardcover.BookMatch{EditionUnknown: true}
		}
		match.BookID = bookID
		match.ASINLinked = false
		match.Score = score
		if match.Slug == "" {
			match.Slug = results[idx].Slug
		}
		return match, nil
	}
	return hardcover.BookMatch{}, nil
}
