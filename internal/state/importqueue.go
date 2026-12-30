package state

import (
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Import queue statuses. Queued, Checking and Running items are waiting or
// under way; the rest are finished and stay listed until cleared. A Queued
// item has not been sent to Hardcover and can be cancelled; a Checking one
// was sent, and waits to be checked again, so it can't be.
const (
	ImportQueued    = "queued"
	ImportChecking  = "checking"
	ImportRunning   = "running"
	ImportDone      = "done"
	ImportElsewhere = "elsewhere"
	ImportFailed    = "failed"
)

// ImportItem is one Audible import the user asked for. The queue is saved,
// so imports carry on after a restart, and one worker runs them in order.
type ImportItem struct {
	ASIN   string
	Title  string
	Author string
	// BookID is the Hardcover book the user asked to add the audiobook to,
	// nil to let the server pick.
	BookID *int64
	// Matched and MatchBookID are the book's match when it was queued; the
	// import runs only if the book is still matched the same way.
	Matched     bool
	MatchBookID int64
	Status      string
	Message     string
	// ResultBookID, EditionID, Slug and Linked say where a finished import
	// put the audiobook.
	ResultBookID int64
	EditionID    int64
	Slug         string
	Linked       bool
	// Attempts counts every run; Failures counts the runs in a row that
	// couldn't reach Hardcover, which is what the queue gives up on.
	Attempts  int
	Failures  int
	QueuedAt  time.Time
	UpdatedAt time.Time
	// NextTryAt is when a queued item that waits on Hardcover is looked at
	// again.
	NextTryAt time.Time
}

// Finished reports whether the item no longer waits or runs.
func (i ImportItem) Finished() bool {
	return i.Status != ImportQueued && i.Status != ImportChecking && i.Status != ImportRunning
}

const importQueueSchema = `
CREATE TABLE IF NOT EXISTS import_queue (
    asin TEXT PRIMARY KEY,
    title TEXT NOT NULL DEFAULT '',
    author TEXT NOT NULL DEFAULT '',
    book_id INTEGER,
    matched INTEGER NOT NULL DEFAULT 0,
    match_book_id INTEGER NOT NULL DEFAULT 0,
    status TEXT NOT NULL,
    message TEXT NOT NULL DEFAULT '',
    result_book_id INTEGER NOT NULL DEFAULT 0,
    edition_id INTEGER NOT NULL DEFAULT 0,
    slug TEXT NOT NULL DEFAULT '',
    linked INTEGER NOT NULL DEFAULT 0,
    attempts INTEGER NOT NULL DEFAULT 0,
    failures INTEGER NOT NULL DEFAULT 0,
    queued_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    next_try_at TEXT NOT NULL
);`

const importColumns = `asin, title, author, book_id, matched, match_book_id, status, message,
	result_book_id, edition_id, slug, linked, attempts, failures, queued_at, updated_at, next_try_at`

func scanImport(scan func(dest ...any) error) (ImportItem, error) {
	var it ImportItem
	var bookID sql.NullInt64
	var matched, linked int
	var queuedAt, updatedAt, nextTry string
	if err := scan(&it.ASIN, &it.Title, &it.Author, &bookID, &matched, &it.MatchBookID, &it.Status, &it.Message,
		&it.ResultBookID, &it.EditionID, &it.Slug, &linked, &it.Attempts, &it.Failures, &queuedAt, &updatedAt, &nextTry); err != nil {
		return it, err
	}
	if bookID.Valid {
		it.BookID = &bookID.Int64
	}
	it.Matched, it.Linked = matched == 1, linked == 1
	it.QueuedAt, _ = time.Parse(time.RFC3339Nano, queuedAt)
	it.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updatedAt)
	it.NextTryAt, _ = time.Parse(time.RFC3339Nano, nextTry)
	return it, nil
}

// queueTimeLayout writes queue times at a fixed width, so the database
// orders and compares them as text correctly (RFC3339Nano drops trailing
// zeros, which breaks that).
const queueTimeLayout = "2006-01-02T15:04:05.000000000Z"

func queueTime(t time.Time) string { return t.UTC().Format(queueTimeLayout) }

func nowText() string { return queueTime(time.Now()) }

// sentStatus is the status a newly queued book starts in, given its ASIN as
// the parameter: Checking when an import of it was already sent and isn't
// confirmed (a pending import is recorded), so it is only checked and
// can't be cancelled; Queued otherwise.
const sentStatus = `(CASE WHEN EXISTS (SELECT 1 FROM pending_imports p WHERE p.asin = ?) THEN 'checking' ELSE 'queued' END)`

// EnqueueImport adds an import to the end of the queue. A finished item for
// the same book is replaced; a waiting or running one is kept, and added is
// false.
func (s *Store) EnqueueImport(it ImportItem) (added bool, err error) {
	now := nowText()
	res, err := s.db.Exec(`
		INSERT INTO import_queue (asin, title, author, book_id, matched, match_book_id, status, queued_at, updated_at, next_try_at)
		VALUES (?, ?, ?, ?, ?, ?, `+sentStatus+`, ?, ?, ?)
		ON CONFLICT(asin) DO UPDATE SET
			title = excluded.title, author = excluded.author, book_id = excluded.book_id,
			matched = excluded.matched, match_book_id = excluded.match_book_id,
			status = excluded.status, message = '', result_book_id = 0, edition_id = 0,
			slug = '', linked = 0, attempts = 0, failures = 0, queued_at = excluded.queued_at,
			updated_at = excluded.updated_at, next_try_at = excluded.next_try_at
		WHERE import_queue.status NOT IN ('queued', 'checking', 'running')`,
		it.ASIN, it.Title, it.Author, it.BookID, boolToInt(it.Matched), it.MatchBookID, it.ASIN, now, now, now)
	if err != nil {
		return false, fmt.Errorf("queue import %q: %w", it.ASIN, err)
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// QueuedImport returns the book's queue item, nil when it has none.
func (s *Store) QueuedImport(asin string) (*ImportItem, error) {
	it, err := scanImport(s.db.QueryRow(`SELECT `+importColumns+` FROM import_queue WHERE asin = ?`, asin).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read queued import %q: %w", asin, err)
	}
	return &it, nil
}

// ImportQueue lists every item in the order they were queued.
func (s *Store) ImportQueue() ([]ImportItem, error) {
	rows, err := s.db.Query(`SELECT ` + importColumns + ` FROM import_queue ORDER BY queued_at, asin`)
	if err != nil {
		return nil, fmt.Errorf("list import queue: %w", err)
	}
	defer rows.Close()
	var out []ImportItem
	for rows.Next() {
		it, err := scanImport(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("scan import queue row: %w", err)
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// NextImport marks the first queued item that is due as running and
// returns it; nil when none is due.
func (s *Store) NextImport(now time.Time) (*ImportItem, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, fmt.Errorf("next import: %w", err)
	}
	defer tx.Rollback()
	it, err := scanImport(tx.QueryRow(`
		SELECT `+importColumns+` FROM import_queue
		WHERE status IN ('queued', 'checking') AND next_try_at <= ?
		ORDER BY queued_at, asin LIMIT 1`, queueTime(now)).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("next import: %w", err)
	}
	if _, err := tx.Exec(`UPDATE import_queue SET status = 'running', attempts = attempts + 1, message = '', updated_at = ? WHERE asin = ?`,
		nowText(), it.ASIN); err != nil {
		return nil, fmt.Errorf("start import %q: %w", it.ASIN, err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("start import %q: %w", it.ASIN, err)
	}
	it.Status = ImportRunning
	it.Attempts++
	it.Message = ""
	return &it, nil
}

// NextImportDue returns when the next queued item is due; ok is false when
// nothing is queued.
func (s *Store) NextImportDue() (at time.Time, ok bool, err error) {
	var next sql.NullString
	if err := s.db.QueryRow(`SELECT MIN(next_try_at) FROM import_queue WHERE status IN ('queued', 'checking')`).Scan(&next); err != nil {
		return time.Time{}, false, fmt.Errorf("next import due: %w", err)
	}
	if !next.Valid {
		return time.Time{}, false, nil
	}
	at, _ = time.Parse(time.RFC3339Nano, next.String)
	return at, true, nil
}

// RetryImport puts a running item back in the queue, to be tried again at
// next, with message saying why it waits. It goes back as Checking when
// the import was already sent to Hardcover (a pending import is recorded),
// so it can't be cancelled. failed counts one more failure to reach
// Hardcover; otherwise the failures in a row start over.
func (s *Store) RetryImport(asin string, next time.Time, message string, failed bool) error {
	_, err := s.db.Exec(`
		UPDATE import_queue SET
			status = CASE WHEN EXISTS (SELECT 1 FROM pending_imports p WHERE p.asin = import_queue.asin) THEN 'checking' ELSE 'queued' END,
			failures = CASE WHEN ? THEN failures + 1 ELSE 0 END,
			message = ?, next_try_at = ?, updated_at = ?
		WHERE asin = ? AND status = 'running'`,
		failed, message, queueTime(next), nowText(), asin)
	if err != nil {
		return fmt.Errorf("retry import %q: %w", asin, err)
	}
	return nil
}

// SetImportMessage says what a running item is waiting on.
func (s *Store) SetImportMessage(asin, message string) error {
	_, err := s.db.Exec(`UPDATE import_queue SET message = ?, updated_at = ? WHERE asin = ? AND status = 'running'`,
		message, nowText(), asin)
	if err != nil {
		return fmt.Errorf("set import message %q: %w", asin, err)
	}
	return nil
}

// FinishImport records a running item's outcome. status must be one of
// ImportDone, ImportElsewhere or ImportFailed.
func (s *Store) FinishImport(it ImportItem) error {
	switch it.Status {
	case ImportDone, ImportElsewhere, ImportFailed:
	default:
		return fmt.Errorf("finish import %q: %q is not a finished status", it.ASIN, it.Status)
	}
	_, err := s.db.Exec(`
		UPDATE import_queue SET status = ?, message = ?, result_book_id = ?, edition_id = ?, slug = ?, linked = ?, updated_at = ?
		WHERE asin = ? AND status = 'running'`,
		it.Status, it.Message, it.ResultBookID, it.EditionID, it.Slug, boolToInt(it.Linked), nowText(), it.ASIN)
	if err != nil {
		return fmt.Errorf("finish import %q: %w", it.ASIN, err)
	}
	return nil
}

// RequeueRunningImports puts items left running (the app stopped, or their
// outcome couldn't be saved) back in the queue, due now. One whose import
// was sent goes back as Checking: the next run only checks.
func (s *Store) RequeueRunningImports() (int, error) {
	res, err := s.db.Exec(`
		UPDATE import_queue SET
			status = CASE WHEN EXISTS (SELECT 1 FROM pending_imports p WHERE p.asin = import_queue.asin) THEN 'checking' ELSE 'queued' END,
			next_try_at = ?, updated_at = ?
		WHERE status = 'running'`,
		nowText(), nowText())
	if err != nil {
		return 0, fmt.Errorf("requeue running imports: %w", err)
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// CancelQueuedImports removes every item that hasn't been sent to
// Hardcover yet and returns how many, and how many sent ones carry on.
func (s *Store) CancelQueuedImports() (cancelled, carryOn int, err error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, 0, fmt.Errorf("cancel queued imports: %w", err)
	}
	defer tx.Rollback()
	res, err := tx.Exec(`DELETE FROM import_queue WHERE status = 'queued'
		AND NOT EXISTS (SELECT 1 FROM pending_imports p WHERE p.asin = import_queue.asin)`)
	if err != nil {
		return 0, 0, fmt.Errorf("cancel queued imports: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, 0, fmt.Errorf("cancel queued imports: %w", err)
	}
	if err := tx.QueryRow(`SELECT COUNT(*) FROM import_queue WHERE status IN ('queued', 'checking', 'running')`).Scan(&carryOn); err != nil {
		return 0, 0, fmt.Errorf("cancel queued imports: %w", err)
	}
	return int(n), carryOn, tx.Commit()
}

// CancelQueuedImport removes the book's item if it is still waiting its
// turn; ok is false when it isn't (running, finished or not queued).
func (s *Store) CancelQueuedImport(asin string) (bool, error) {
	res, err := s.db.Exec(`DELETE FROM import_queue WHERE asin = ? AND status = 'queued'
		AND NOT EXISTS (SELECT 1 FROM pending_imports p WHERE p.asin = import_queue.asin)`, asin)
	if err != nil {
		return false, fmt.Errorf("cancel queued import %q: %w", asin, err)
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// ClearAddedImports removes the imports that finished as added. Failed
// ones and ones that landed elsewhere stay, since they still need the user.
func (s *Store) ClearAddedImports() error {
	if _, err := s.db.Exec(`DELETE FROM import_queue WHERE status = 'done'`); err != nil {
		return fmt.Errorf("clear added imports: %w", err)
	}
	return nil
}

// RemoveFinishedImport removes one finished item from the list; ok is false
// when the book's import is still waiting or running.
func (s *Store) RemoveFinishedImport(asin string) (bool, error) {
	res, err := s.db.Exec(`DELETE FROM import_queue WHERE asin = ? AND status NOT IN ('queued', 'checking', 'running')`, asin)
	if err != nil {
		return false, fmt.Errorf("remove finished import %q: %w", asin, err)
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// MissingAudioCandidate is a book on the missing-audiobook list, with what
// would keep "Add all missing" from queuing it.
type MissingAudioCandidate struct {
	ASIN, Title, Author string
	BookID              int64
	// HasAudiobook is true when Hardcover has an audiobook edition that
	// isn't linked to the ASIN, false when it has none.
	HasAudiobook bool
	Pending      bool   // an import was sent and isn't confirmed yet
	Elsewhere    bool   // an earlier import landed somewhere else
	NotWanted    bool   // the user marked the book Not wanted
	QueueStatus  string // its import queue status, "" when it has none
}

// Eligible reports whether "Add all missing" would queue the book.
func (c MissingAudioCandidate) Eligible() bool {
	active := c.QueueStatus == ImportQueued || c.QueueStatus == ImportChecking || c.QueueStatus == ImportRunning
	return !c.Pending && !c.Elsewhere && !c.NotWanted && !active
}

// MissingAudioCandidates lists the books on the missing-audiobook list (see
// ListMissingAudio) in one query, with what stands in the way of each.
func (s *Store) MissingAudioCandidates() ([]MissingAudioCandidate, error) {
	rows, err := s.db.Query(`
		SELECT e.asin, e.title, e.author, e.book_id, e.audiobook,
		       p.asin IS NOT NULL, c.asin IS NOT NULL, COALESCE(r.decision, '') = 'not_wanted', COALESCE(q.status, '')
		FROM book_editions e
		JOIN sync_state s ON s.asin = e.asin
		LEFT JOIN pending_imports p ON p.asin = e.asin
		LEFT JOIN import_conflicts c ON c.asin = e.asin
		LEFT JOIN review_books r ON r.asin = e.asin
		LEFT JOIN import_queue q ON q.asin = e.asin
		WHERE e.asin_linked = 0 AND e.dismissed = 0 AND e.imported = 0
		  AND s.unmatched = 0 AND s.hardcover_book_id = e.book_id
		ORDER BY e.title, e.asin`)
	if err != nil {
		return nil, fmt.Errorf("list missing audiobook candidates: %w", err)
	}
	defer rows.Close()
	var out []MissingAudioCandidate
	for rows.Next() {
		var c MissingAudioCandidate
		if err := rows.Scan(&c.ASIN, &c.Title, &c.Author, &c.BookID, &c.HasAudiobook, &c.Pending, &c.Elsewhere, &c.NotWanted, &c.QueueStatus); err != nil {
			return nil, fmt.Errorf("scan missing audiobook candidate: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// EnqueueImports queues several imports in one transaction: all of them,
// or none if a write fails. A book already waiting or running is kept, and
// not counted.
func (s *Store) EnqueueImports(items []ImportItem) (added int, err error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, fmt.Errorf("queue imports: %w", err)
	}
	defer tx.Rollback()
	now := time.Now().UTC()
	for i, it := range items {
		// Keep the order they were given in.
		at := queueTime(now.Add(time.Duration(i) * time.Microsecond))
		res, err := tx.Exec(`
			INSERT INTO import_queue (asin, title, author, book_id, matched, match_book_id, status, queued_at, updated_at, next_try_at)
			VALUES (?, ?, ?, ?, ?, ?, `+sentStatus+`, ?, ?, ?)
			ON CONFLICT(asin) DO UPDATE SET
				title = excluded.title, author = excluded.author, book_id = excluded.book_id,
				matched = excluded.matched, match_book_id = excluded.match_book_id,
				status = excluded.status, message = '', result_book_id = 0, edition_id = 0,
				slug = '', linked = 0, attempts = 0, failures = 0, queued_at = excluded.queued_at,
				updated_at = excluded.updated_at, next_try_at = excluded.next_try_at
			WHERE import_queue.status NOT IN ('queued', 'checking', 'running')`,
			it.ASIN, it.Title, it.Author, it.BookID, boolToInt(it.Matched), it.MatchBookID, it.ASIN, at, at, at)
		if err != nil {
			return 0, fmt.Errorf("queue import %q: %w", it.ASIN, err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return 0, fmt.Errorf("queue import %q: %w", it.ASIN, err)
		}
		added += int(n)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("queue imports: %w", err)
	}
	return added, nil
}

// QueueUnfollowedPendingImports queues a check for every pending import
// the queue isn't following (sent before the queue existed, or whose item
// was removed), so it is checked and finished rather than left pending.
func (s *Store) QueueUnfollowedPendingImports() (int, error) {
	now := nowText()
	res, err := s.db.Exec(`
		INSERT INTO import_queue (asin, title, author, book_id, matched, match_book_id, status, queued_at, updated_at, next_try_at)
		SELECT p.asin, COALESCE(s.title, ''), COALESCE(s.author, ''), p.book_id,
		       CASE WHEN s.unmatched = 0 AND s.hardcover_book_id IS NOT NULL THEN 1 ELSE 0 END,
		       CASE WHEN s.unmatched = 0 THEN COALESCE(s.hardcover_book_id, 0) ELSE 0 END,
		       'checking', ?, ?, ?
		FROM pending_imports p
		JOIN sync_state s ON s.asin = p.asin
		WHERE NOT EXISTS (SELECT 1 FROM import_queue q WHERE q.asin = p.asin)`, now, now, now)
	if err != nil {
		return 0, fmt.Errorf("queue unfollowed pending imports: %w", err)
	}
	n, err := res.RowsAffected()
	return int(n), err
}
