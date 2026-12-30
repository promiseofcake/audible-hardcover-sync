package state

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Edition fix statuses. A queued fix waits for the worker; running is
// under way; the rest are finished. Restored means the user put the book
// back on its earlier edition.
const (
	FixQueued   = "queued"
	FixRunning  = "running"
	FixDone     = "done"
	FixSkipped  = "skipped"
	FixFailed   = "failed"
	FixRestored = "restored"
)

// EditionFix moves one Hardcover library entry from the edition it was
// synced to onto the audiobook edition linked to the Audible copy. Only the
// user's own entry and reads change, never Hardcover's catalog.
type EditionFix struct {
	ASIN       string
	Title      string
	Author     string
	UserBookID int64
	// FromEditionID is the entry's edition when the user confirmed the
	// move (nil: none), ToEditionID the audiobook edition.
	FromEditionID *int64
	ToEditionID   int64
	// Created says the app added the entry, rather than the user.
	Created bool
	Status  string
	Message string
	// MovedReadIDs are the reads moved along with the entry, so Put back
	// moves the same ones back.
	MovedReadIDs []int64
	QueuedAt     time.Time
	UpdatedAt    time.Time
}

const editionFixSchema = `
CREATE TABLE IF NOT EXISTS edition_fixes (
    asin TEXT PRIMARY KEY,
    title TEXT NOT NULL DEFAULT '',
    author TEXT NOT NULL DEFAULT '',
    user_book_id INTEGER NOT NULL,
    from_edition_id INTEGER,
    to_edition_id INTEGER NOT NULL,
    created INTEGER NOT NULL DEFAULT 0,
    status TEXT NOT NULL,
    message TEXT NOT NULL DEFAULT '',
    moved_read_ids TEXT NOT NULL DEFAULT '[]',
    queued_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);`

const editionFixColumns = `asin, title, author, user_book_id, from_edition_id, to_edition_id, created, status, message, moved_read_ids, queued_at, updated_at`

func scanEditionFix(scan func(dest ...any) error) (EditionFix, error) {
	var f EditionFix
	var from sql.NullInt64
	var created int
	var moved, queuedAt, updatedAt string
	if err := scan(&f.ASIN, &f.Title, &f.Author, &f.UserBookID, &from, &f.ToEditionID, &created, &f.Status, &f.Message, &moved, &queuedAt, &updatedAt); err != nil {
		return f, err
	}
	if from.Valid {
		f.FromEditionID = &from.Int64
	}
	f.Created = created == 1
	_ = json.Unmarshal([]byte(moved), &f.MovedReadIDs)
	f.QueuedAt, _ = time.Parse(queueTimeLayout, queuedAt)
	f.UpdatedAt, _ = time.Parse(queueTimeLayout, updatedAt)
	return f, nil
}

// QueueEditionFixes queues moves in one transaction. A book with a fix
// waiting or running is kept, and not counted; a finished one is replaced.
func (s *Store) QueueEditionFixes(fixes []EditionFix) (added int, err error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, fmt.Errorf("queue edition fixes: %w", err)
	}
	defer tx.Rollback()
	now := time.Now()
	for i, f := range fixes {
		at := queueTime(now.Add(time.Duration(i) * time.Microsecond))
		res, err := tx.Exec(`
			INSERT INTO edition_fixes (asin, title, author, user_book_id, from_edition_id, to_edition_id, created, status, queued_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, 'queued', ?, ?)
			ON CONFLICT(asin) DO UPDATE SET
				title = excluded.title, author = excluded.author, user_book_id = excluded.user_book_id,
				from_edition_id = excluded.from_edition_id, to_edition_id = excluded.to_edition_id,
				created = excluded.created, status = 'queued', message = '', moved_read_ids = '[]',
				queued_at = excluded.queued_at, updated_at = excluded.updated_at
			WHERE edition_fixes.status NOT IN ('queued', 'running')`,
			f.ASIN, f.Title, f.Author, f.UserBookID, f.FromEditionID, f.ToEditionID, boolToInt(f.Created), at, at)
		if err != nil {
			return 0, fmt.Errorf("queue edition fix %q: %w", f.ASIN, err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return 0, fmt.Errorf("queue edition fix %q: %w", f.ASIN, err)
		}
		added += int(n)
	}
	return added, tx.Commit()
}

// EditionFixes lists every fix in the order they were queued.
func (s *Store) EditionFixes() ([]EditionFix, error) {
	rows, err := s.db.Query(`SELECT ` + editionFixColumns + ` FROM edition_fixes ORDER BY queued_at, asin`)
	if err != nil {
		return nil, fmt.Errorf("list edition fixes: %w", err)
	}
	defer rows.Close()
	var out []EditionFix
	for rows.Next() {
		f, err := scanEditionFix(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("scan edition fix: %w", err)
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// EditionFixFor returns the book's fix, nil when it has none.
func (s *Store) EditionFixFor(asin string) (*EditionFix, error) {
	f, err := scanEditionFix(s.db.QueryRow(`SELECT `+editionFixColumns+` FROM edition_fixes WHERE asin = ?`, asin).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read edition fix %q: %w", asin, err)
	}
	return &f, nil
}

// NextEditionFix marks the first queued fix as running and returns it;
// nil when none waits.
func (s *Store) NextEditionFix() (*EditionFix, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, fmt.Errorf("next edition fix: %w", err)
	}
	defer tx.Rollback()
	f, err := scanEditionFix(tx.QueryRow(`SELECT ` + editionFixColumns + ` FROM edition_fixes WHERE status = 'queued' ORDER BY queued_at, asin LIMIT 1`).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("next edition fix: %w", err)
	}
	if _, err := tx.Exec(`UPDATE edition_fixes SET status = 'running', updated_at = ? WHERE asin = ?`, nowText(), f.ASIN); err != nil {
		return nil, fmt.Errorf("start edition fix %q: %w", f.ASIN, err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("start edition fix %q: %w", f.ASIN, err)
	}
	f.Status = FixRunning
	return &f, nil
}

// FinishEditionFix records a fix's outcome, and the reads it moved.
func (s *Store) FinishEditionFix(asin, status, message string, movedReadIDs []int64) error {
	switch status {
	case FixDone, FixSkipped, FixFailed, FixRestored, FixQueued:
	default:
		return fmt.Errorf("finish edition fix %q: %q is not an outcome", asin, status)
	}
	if movedReadIDs == nil {
		movedReadIDs = []int64{}
	}
	moved, _ := json.Marshal(movedReadIDs)
	if _, err := s.db.Exec(`UPDATE edition_fixes SET status = ?, message = ?, moved_read_ids = ?, updated_at = ? WHERE asin = ?`,
		status, message, string(moved), nowText(), asin); err != nil {
		return fmt.Errorf("finish edition fix %q: %w", asin, err)
	}
	return nil
}

// RequeueRunningEditionFixes puts fixes left running back in the queue.
// A fix only sets editions, so running it again does no harm.
func (s *Store) RequeueRunningEditionFixes() (int, error) {
	res, err := s.db.Exec(`UPDATE edition_fixes SET status = 'queued', updated_at = ? WHERE status = 'running'`, nowText())
	if err != nil {
		return 0, fmt.Errorf("requeue running edition fixes: %w", err)
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// CancelEditionFixes removes the fixes still waiting, and returns how many.
func (s *Store) CancelEditionFixes() (int, error) {
	res, err := s.db.Exec(`DELETE FROM edition_fixes WHERE status = 'queued'`)
	if err != nil {
		return 0, fmt.Errorf("cancel edition fixes: %w", err)
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// ClearFinishedEditionFixes removes the fixes that were skipped, failed or
// put back. Moved books stay listed, so they can still be put back.
func (s *Store) ClearFinishedEditionFixes() error {
	if _, err := s.db.Exec(`DELETE FROM edition_fixes WHERE status IN ('skipped', 'failed', 'restored')`); err != nil {
		return fmt.Errorf("clear edition fixes: %w", err)
	}
	return nil
}

// EditionFixCandidate is a synced book whose audiobook edition, linked to
// its Audible ASIN, is known; whether its Hardcover entry is on that
// edition takes a look at Hardcover.
type EditionFixCandidate struct {
	ASIN, Title, Author string
	BookID              int64
	EditionID           int64 // the linked audiobook edition
	Slug                string
	// Created says the app added the book to the user's library.
	Created   bool
	NotWanted bool
	// FixStatus is the book's edition fix status, "" when it has none.
	FixStatus string
}

// EditionFixCandidates lists the matched books whose linked audiobook
// edition is known, in one query.
func (s *Store) EditionFixCandidates() ([]EditionFixCandidate, error) {
	rows, err := s.db.Query(`
		SELECT s.asin, s.title, s.author, s.hardcover_book_id, e.edition_id, e.slug,
		       EXISTS (SELECT 1 FROM sync_actions a WHERE a.asin = s.asin AND a.kind = 'inserted'),
		       COALESCE(r.decision, '') = 'not_wanted', COALESCE(f.status, '')
		FROM sync_state s
		JOIN book_editions e ON e.asin = s.asin AND e.book_id = s.hardcover_book_id
		LEFT JOIN review_books r ON r.asin = s.asin
		LEFT JOIN edition_fixes f ON f.asin = s.asin
		WHERE s.unmatched = 0 AND e.audiobook = 1 AND e.asin_linked = 1 AND e.edition_id IS NOT NULL
		ORDER BY s.title, s.asin`)
	if err != nil {
		return nil, fmt.Errorf("list edition fix candidates: %w", err)
	}
	defer rows.Close()
	var out []EditionFixCandidate
	for rows.Next() {
		var c EditionFixCandidate
		if err := rows.Scan(&c.ASIN, &c.Title, &c.Author, &c.BookID, &c.EditionID, &c.Slug, &c.Created, &c.NotWanted, &c.FixStatus); err != nil {
			return nil, fmt.Errorf("scan edition fix candidate: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
