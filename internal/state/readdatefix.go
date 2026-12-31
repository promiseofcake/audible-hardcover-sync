package state

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Read date fix statuses, as for edition fixes: queued waits, running is
// under way, the rest are finished. Restored means the user put the
// read's earlier dates back.
const (
	DatesQueued   = "queued"
	DatesRunning  = "running"
	DatesDone     = "done"
	DatesSkipped  = "skipped"
	DatesFailed   = "failed"
	DatesRestored = "restored"
	// DatesUnverified means a write was sent but Hardcover couldn't be
	// asked whether it landed. The worker checks again later; until then
	// the fix keeps its earlier dates for Put back, and Clear finished
	// leaves it.
	DatesUnverified = "unverified"
)

// ReadDateRecheckAfter is how long an unverified fix waits before the
// worker asks Hardcover again.
var ReadDateRecheckAfter = 2 * time.Minute

// ReadDateFix sets the dates of one read the app created on Hardcover.
// Dates are YYYY-MM-DD, "" for none. The previous dates are kept so Put
// back can restore them; the fix only goes ahead while the read still has
// them.
type ReadDateFix struct {
	ReadID       int64
	ASIN         string
	Title        string
	Author       string
	UserBookID   int64
	PrevStarted  string
	PrevFinished string
	NewStarted   string
	NewFinished  string
	Status       string
	Message      string
	// WriteAttempted is saved before the write to Hardcover, so a fix that
	// finds the new dates already there can tell its own write (done, can
	// be put back) from the user's (skipped, nothing to put back).
	WriteAttempted bool
	QueuedAt       time.Time
	UpdatedAt      time.Time
}

const readDateFixSchema = `
CREATE TABLE IF NOT EXISTS read_date_fixes (
    read_id INTEGER PRIMARY KEY,
    asin TEXT NOT NULL,
    title TEXT NOT NULL DEFAULT '',
    author TEXT NOT NULL DEFAULT '',
    user_book_id INTEGER NOT NULL DEFAULT 0,
    prev_started TEXT NOT NULL DEFAULT '',
    prev_finished TEXT NOT NULL DEFAULT '',
    new_started TEXT NOT NULL DEFAULT '',
    new_finished TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL,
    message TEXT NOT NULL DEFAULT '',
    queued_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    write_attempted INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_read_date_fixes_asin ON read_date_fixes (asin);`

const readDateFixColumns = `read_id, asin, title, author, user_book_id, prev_started, prev_finished, new_started, new_finished, status, message, queued_at, updated_at, write_attempted`

func scanReadDateFix(scan func(dest ...any) error) (ReadDateFix, error) {
	var f ReadDateFix
	var queuedAt, updatedAt string
	var attempted int
	if err := scan(&f.ReadID, &f.ASIN, &f.Title, &f.Author, &f.UserBookID, &f.PrevStarted, &f.PrevFinished,
		&f.NewStarted, &f.NewFinished, &f.Status, &f.Message, &queuedAt, &updatedAt, &attempted); err != nil {
		return f, err
	}
	f.WriteAttempted = attempted == 1
	f.QueuedAt, _ = time.Parse(queueTimeLayout, queuedAt)
	f.UpdatedAt, _ = time.Parse(queueTimeLayout, updatedAt)
	return f, nil
}

// QueueReadDateFixes queues fixes in one transaction. Only a fix that
// changed nothing (skipped, failed before writing, or put back) is
// replaced; a read with a fix waiting, running, done or unverified is
// kept, and not counted, so queueing again never loses the earlier dates
// Put back needs.
func (s *Store) QueueReadDateFixes(fixes []ReadDateFix) (added int, err error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, fmt.Errorf("queue read date fixes: %w", err)
	}
	defer tx.Rollback()
	now := time.Now()
	for i, f := range fixes {
		at := queueTime(now.Add(time.Duration(i) * time.Microsecond))
		res, err := tx.Exec(`
			INSERT INTO read_date_fixes (read_id, asin, title, author, user_book_id, prev_started, prev_finished, new_started, new_finished, status, queued_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 'queued', ?, ?)
			ON CONFLICT(read_id) DO UPDATE SET
				asin = excluded.asin, title = excluded.title, author = excluded.author, user_book_id = excluded.user_book_id,
				prev_started = excluded.prev_started, prev_finished = excluded.prev_finished,
				new_started = excluded.new_started, new_finished = excluded.new_finished,
				status = 'queued', message = '', queued_at = excluded.queued_at, updated_at = excluded.updated_at,
				write_attempted = 0
			WHERE read_date_fixes.status IN ('skipped', 'failed', 'restored')`,
			f.ReadID, f.ASIN, f.Title, f.Author, f.UserBookID, f.PrevStarted, f.PrevFinished, f.NewStarted, f.NewFinished, at, at)
		if err != nil {
			return 0, fmt.Errorf("queue read date fix %d: %w", f.ReadID, err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return 0, fmt.Errorf("queue read date fix %d: %w", f.ReadID, err)
		}
		added += int(n)
	}
	return added, tx.Commit()
}

// ReadDateFixes lists every fix in the order they were queued.
func (s *Store) ReadDateFixes() ([]ReadDateFix, error) {
	rows, err := s.db.Query(`SELECT ` + readDateFixColumns + ` FROM read_date_fixes ORDER BY queued_at, read_id`)
	if err != nil {
		return nil, fmt.Errorf("list read date fixes: %w", err)
	}
	defer rows.Close()
	var out []ReadDateFix
	for rows.Next() {
		f, err := scanReadDateFix(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("scan read date fix: %w", err)
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// ReadDateFixFor returns the read's fix, nil when it has none.
func (s *Store) ReadDateFixFor(readID int64) (*ReadDateFix, error) {
	f, err := scanReadDateFix(s.db.QueryRow(`SELECT `+readDateFixColumns+` FROM read_date_fixes WHERE read_id = ?`, readID).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read date fix %d: %w", readID, err)
	}
	return &f, nil
}

// NextReadDateFix marks the first queued fix as running and returns it,
// or else an unverified one due for another check; nil when none waits.
func (s *Store) NextReadDateFix() (*ReadDateFix, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, fmt.Errorf("next read date fix: %w", err)
	}
	defer tx.Rollback()
	f, err := scanReadDateFix(tx.QueryRow(`SELECT `+readDateFixColumns+` FROM read_date_fixes
		WHERE status = 'queued' OR (status = 'unverified' AND updated_at <= ?)
		ORDER BY status = 'unverified', queued_at, read_id LIMIT 1`, queueTime(time.Now().Add(-ReadDateRecheckAfter))).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("next read date fix: %w", err)
	}
	if _, err := tx.Exec(`UPDATE read_date_fixes SET status = 'running', updated_at = ? WHERE read_id = ?`, nowText(), f.ReadID); err != nil {
		return nil, fmt.Errorf("start read date fix %d: %w", f.ReadID, err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("start read date fix %d: %w", f.ReadID, err)
	}
	f.Status = DatesRunning
	return &f, nil
}

// FinishReadDateFix records a fix's outcome. DatesQueued puts it back in
// the queue.
func (s *Store) FinishReadDateFix(readID int64, status, message string) error {
	switch status {
	case DatesDone, DatesSkipped, DatesFailed, DatesRestored, DatesQueued, DatesUnverified:
	default:
		return fmt.Errorf("finish read date fix %d: %q is not an outcome", readID, status)
	}
	// Failing before a write, or confirming the write didn't land, means
	// nothing changed: the attempt mark goes.
	if _, err := s.db.Exec(`UPDATE read_date_fixes SET status = ?, message = ?, updated_at = ?,
		write_attempted = CASE WHEN ? IN ('failed', 'skipped') THEN 0 ELSE write_attempted END WHERE read_id = ?`,
		status, message, nowText(), status, readID); err != nil {
		return fmt.Errorf("finish read date fix %d: %w", readID, err)
	}
	return nil
}

// MarkReadDateWriteAttempted records, before the write, that a fix is
// about to change its read on Hardcover.
func (s *Store) MarkReadDateWriteAttempted(readID int64) error {
	if _, err := s.db.Exec(`UPDATE read_date_fixes SET write_attempted = 1, updated_at = ? WHERE read_id = ?`, nowText(), readID); err != nil {
		return fmt.Errorf("mark read date write %d: %w", readID, err)
	}
	return nil
}

// RequeueRunningReadDateFixes puts fixes left running back in the queue.
// One that may have written is checked again as unverified, at once.
func (s *Store) RequeueRunningReadDateFixes() (int, error) {
	res, err := s.db.Exec(`UPDATE read_date_fixes SET status = CASE WHEN write_attempted = 1 THEN 'unverified' ELSE 'queued' END,
		updated_at = ? WHERE status = 'running'`, queueTime(time.Now().Add(-ReadDateRecheckAfter)))
	if err != nil {
		return 0, fmt.Errorf("requeue running read date fixes: %w", err)
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// CancelReadDateFixes removes the fixes still waiting that haven't
// written anything, and returns how many.
func (s *Store) CancelReadDateFixes() (int, error) {
	res, err := s.db.Exec(`DELETE FROM read_date_fixes WHERE status = 'queued' AND write_attempted = 0`)
	if err != nil {
		return 0, fmt.Errorf("cancel read date fixes: %w", err)
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// ClearFinishedReadDateFixes removes the fixes that were skipped, failed
// or put back. Changed and unverified reads stay listed, so they can still
// be put back.
func (s *Store) ClearFinishedReadDateFixes() error {
	if _, err := s.db.Exec(`DELETE FROM read_date_fixes WHERE status IN ('skipped', 'failed', 'restored')`); err != nil {
		return fmt.Errorf("clear read date fixes: %w", err)
	}
	return nil
}

// ReadDateCandidate is a write the app logged that created reads on
// Hardcover: adding a book, or moving one to a new status.
type ReadDateCandidate struct {
	ASIN, Title, Author, Slug string
	UserBookID                int64
	// ReadIDs are the reads the write created: the app's, never the
	// user's.
	ReadIDs []int64
	// At is when the write was made: the day Hardcover put on its reads.
	At        time.Time
	NotWanted bool
	// Relistened says the app has tracked a re-listen of the book, so
	// Audible's finish date may belong to a later listen than this read.
	Relistened bool
}

// ReadDateCandidates lists the logged writes that created reads, oldest
// first.
func (s *Store) ReadDateCandidates() ([]ReadDateCandidate, error) {
	rows, err := s.db.Query(`
		SELECT a.asin, a.user_book_id, a.created_read_ids, a.at,
		       COALESCE(NULLIF(st.title, ''), r.title, ''), COALESCE(NULLIF(st.author, ''), r.author, ''),
		       COALESCE(e.slug, ''), COALESCE(r.decision, '') = 'not_wanted',
		       st.relisten_read_id IS NOT NULL OR EXISTS (SELECT 1 FROM sync_actions x WHERE x.asin = a.asin AND x.kind = 'read_started')
		FROM sync_actions a
		LEFT JOIN sync_state st ON st.asin = a.asin
		LEFT JOIN review_books r ON r.asin = a.asin
		LEFT JOIN book_editions e ON e.asin = a.asin
		WHERE a.kind IN ('inserted', 'promoted')
		ORDER BY a.id`)
	if err != nil {
		return nil, fmt.Errorf("list read date candidates: %w", err)
	}
	defer rows.Close()
	var out []ReadDateCandidate
	for rows.Next() {
		var c ReadDateCandidate
		var created, at string
		if err := rows.Scan(&c.ASIN, &c.UserBookID, &created, &at, &c.Title, &c.Author, &c.Slug, &c.NotWanted, &c.Relistened); err != nil {
			return nil, fmt.Errorf("scan read date candidate: %w", err)
		}
		if err := json.Unmarshal([]byte(created), &c.ReadIDs); err != nil || len(c.ReadIDs) == 0 {
			continue
		}
		if c.At, err = time.Parse(time.RFC3339Nano, at); err != nil {
			continue
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// PendingReadDates is a date change a sync couldn't make on Hardcover:
// the book was added or moved, but setting its read's dates failed (or the
// read couldn't be identified). The next sync tries again.
type PendingReadDates struct {
	ID         int64
	ASIN       string
	UserBookID int64
	// ReadID is the read to date; 0 when the sync couldn't tell which.
	ReadID int64
	// Started and Finished are the dates wanted, YYYY-MM-DD or "" for
	// none. KeepStart leaves the read's start as it is (the user's own
	// read, finished in place).
	Started, Finished string
	KeepStart         bool
	Attempts          int
	LastError         string
	CreatedAt         time.Time
}

const pendingReadDatesSchema = `
CREATE TABLE IF NOT EXISTS pending_read_dates (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    asin TEXT NOT NULL,
    user_book_id INTEGER NOT NULL DEFAULT 0,
    read_id INTEGER NOT NULL DEFAULT 0,
    started TEXT NOT NULL DEFAULT '',
    finished TEXT NOT NULL DEFAULT '',
    keep_start INTEGER NOT NULL DEFAULT 0,
    attempts INTEGER NOT NULL DEFAULT 0,
    last_error TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL
);`

// AddPendingReadDates saves a date change for the next sync to retry.
func (s *Store) AddPendingReadDates(p PendingReadDates) error {
	at := p.CreatedAt
	if at.IsZero() {
		at = time.Now()
	}
	if _, err := s.db.Exec(`INSERT INTO pending_read_dates (asin, user_book_id, read_id, started, finished, keep_start, last_error, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, p.ASIN, p.UserBookID, p.ReadID, p.Started, p.Finished, boolToInt(p.KeepStart), p.LastError, queueTime(at)); err != nil {
		return fmt.Errorf("save pending read dates for %q: %w", p.ASIN, err)
	}
	return nil
}

// PendingReadDatesList lists the date changes waiting for a retry, oldest
// first.
func (s *Store) PendingReadDatesList() ([]PendingReadDates, error) {
	rows, err := s.db.Query(`SELECT id, asin, user_book_id, read_id, started, finished, keep_start, attempts, last_error, created_at FROM pending_read_dates ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("list pending read dates: %w", err)
	}
	defer rows.Close()
	var out []PendingReadDates
	for rows.Next() {
		var p PendingReadDates
		var keep int
		var at string
		if err := rows.Scan(&p.ID, &p.ASIN, &p.UserBookID, &p.ReadID, &p.Started, &p.Finished, &keep, &p.Attempts, &p.LastError, &at); err != nil {
			return nil, fmt.Errorf("scan pending read dates: %w", err)
		}
		p.KeepStart = keep == 1
		p.CreatedAt, _ = time.Parse(queueTimeLayout, at)
		out = append(out, p)
	}
	return out, rows.Err()
}

// DropPendingReadDates forgets a pending date change.
func (s *Store) DropPendingReadDates(id int64) error {
	if _, err := s.db.Exec(`DELETE FROM pending_read_dates WHERE id = ?`, id); err != nil {
		return fmt.Errorf("drop pending read dates %d: %w", id, err)
	}
	return nil
}

// RetryPendingReadDatesLater records a failed retry, and the read it
// resolved to, if any.
func (s *Store) RetryPendingReadDatesLater(id, readID int64, lastError string) error {
	if _, err := s.db.Exec(`UPDATE pending_read_dates SET attempts = attempts + 1, read_id = ?, last_error = ? WHERE id = ?`, readID, lastError, id); err != nil {
		return fmt.Errorf("update pending read dates %d: %w", id, err)
	}
	return nil
}
