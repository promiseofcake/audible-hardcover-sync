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
)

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
	QueuedAt     time.Time
	UpdatedAt    time.Time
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
    updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_read_date_fixes_asin ON read_date_fixes (asin);`

const readDateFixColumns = `read_id, asin, title, author, user_book_id, prev_started, prev_finished, new_started, new_finished, status, message, queued_at, updated_at`

func scanReadDateFix(scan func(dest ...any) error) (ReadDateFix, error) {
	var f ReadDateFix
	var queuedAt, updatedAt string
	if err := scan(&f.ReadID, &f.ASIN, &f.Title, &f.Author, &f.UserBookID, &f.PrevStarted, &f.PrevFinished,
		&f.NewStarted, &f.NewFinished, &f.Status, &f.Message, &queuedAt, &updatedAt); err != nil {
		return f, err
	}
	f.QueuedAt, _ = time.Parse(queueTimeLayout, queuedAt)
	f.UpdatedAt, _ = time.Parse(queueTimeLayout, updatedAt)
	return f, nil
}

// QueueReadDateFixes queues fixes in one transaction. A read with a fix
// waiting or running is kept, and not counted; a finished one is replaced.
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
				status = 'queued', message = '', queued_at = excluded.queued_at, updated_at = excluded.updated_at
			WHERE read_date_fixes.status NOT IN ('queued', 'running')`,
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

// NextReadDateFix marks the first queued fix as running and returns it;
// nil when none waits.
func (s *Store) NextReadDateFix() (*ReadDateFix, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, fmt.Errorf("next read date fix: %w", err)
	}
	defer tx.Rollback()
	f, err := scanReadDateFix(tx.QueryRow(`SELECT ` + readDateFixColumns + ` FROM read_date_fixes WHERE status = 'queued' ORDER BY queued_at, read_id LIMIT 1`).Scan)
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
	case DatesDone, DatesSkipped, DatesFailed, DatesRestored, DatesQueued:
	default:
		return fmt.Errorf("finish read date fix %d: %q is not an outcome", readID, status)
	}
	if _, err := s.db.Exec(`UPDATE read_date_fixes SET status = ?, message = ?, updated_at = ? WHERE read_id = ?`,
		status, message, nowText(), readID); err != nil {
		return fmt.Errorf("finish read date fix %d: %w", readID, err)
	}
	return nil
}

// RequeueRunningReadDateFixes puts fixes left running back in the queue.
// A fix sets fixed dates and checks the read first, so running it again
// is safe: a read already on its new dates counts as done.
func (s *Store) RequeueRunningReadDateFixes() (int, error) {
	res, err := s.db.Exec(`UPDATE read_date_fixes SET status = 'queued', updated_at = ? WHERE status = 'running'`, nowText())
	if err != nil {
		return 0, fmt.Errorf("requeue running read date fixes: %w", err)
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// CancelReadDateFixes removes the fixes still waiting, and returns how
// many.
func (s *Store) CancelReadDateFixes() (int, error) {
	res, err := s.db.Exec(`DELETE FROM read_date_fixes WHERE status = 'queued'`)
	if err != nil {
		return 0, fmt.Errorf("cancel read date fixes: %w", err)
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// ClearFinishedReadDateFixes removes the fixes that were skipped, failed
// or put back. Changed reads stay listed, so they can still be put back.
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
}

// ReadDateCandidates lists the logged writes that created reads, oldest
// first.
func (s *Store) ReadDateCandidates() ([]ReadDateCandidate, error) {
	rows, err := s.db.Query(`
		SELECT a.asin, a.user_book_id, a.created_read_ids, a.at,
		       COALESCE(NULLIF(st.title, ''), r.title, ''), COALESCE(NULLIF(st.author, ''), r.author, ''),
		       COALESCE(e.slug, ''), COALESCE(r.decision, '') = 'not_wanted'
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
		if err := rows.Scan(&c.ASIN, &c.UserBookID, &created, &at, &c.Title, &c.Author, &c.Slug, &c.NotWanted); err != nil {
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
