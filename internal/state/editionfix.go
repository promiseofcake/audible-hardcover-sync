package state

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Edition fix statuses. A queued fix waits for the worker; running is
// under way; the rest are finished. Partial means the move started but
// didn't finish (some reads didn't move, or Hardcover's answer left it
// unclear): it keeps what it needs to retry or put back. Restored means
// the user put the book back on its earlier edition.
const (
	FixQueued   = "queued"
	FixRunning  = "running"
	FixDone     = "done"
	FixPartial  = "partial"
	FixSkipped  = "skipped"
	FixFailed   = "failed"
	FixRestored = "restored"
)

// Edition fix phases. A fix with no phase hasn't written anything to
// Hardcover. PhaseMoving is saved, with the reads to move, before the
// first write, so after a restart or a failure the worker knows the
// writes may have started and reconciles with Hardcover instead of
// taking the entry's edition at face value.
const (
	PhaseNone   = ""
	PhaseMoving = "moving"
)

// Edition formats an entry was on before a fix: an audiobook edition, a
// print or ebook one, or unknown (fixes recorded before it was kept).
const (
	FormatAudiobook = "audiobook"
	FormatOther     = "other"
	FormatUnknown   = ""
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
	// FromFormat is FromEditionID's format: FormatAudiobook, FormatOther
	// or FormatUnknown.
	FromFormat string
	// Created says the app added the entry, rather than the user.
	Created bool
	Status  string
	Message string
	// Phase is PhaseMoving once writes may have started.
	Phase string
	// PlanReadIDs are the reads that were on FromEditionID when the move
	// started: the only ones it moves.
	PlanReadIDs []int64
	// MovedReadIDs are the reads confirmed moved along with the entry, so
	// Put back moves the same ones back.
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
    updated_at TEXT NOT NULL,
    from_format TEXT NOT NULL DEFAULT '',
    phase TEXT NOT NULL DEFAULT '',
    plan_read_ids TEXT NOT NULL DEFAULT 'null'
);`

const editionFixColumns = `asin, title, author, user_book_id, from_edition_id, to_edition_id, created, status, message, moved_read_ids, queued_at, updated_at, from_format, phase, plan_read_ids`

func scanEditionFix(scan func(dest ...any) error) (EditionFix, error) {
	var f EditionFix
	var from sql.NullInt64
	var created int
	var moved, queuedAt, updatedAt, plan string
	if err := scan(&f.ASIN, &f.Title, &f.Author, &f.UserBookID, &from, &f.ToEditionID, &created, &f.Status, &f.Message, &moved, &queuedAt, &updatedAt, &f.FromFormat, &f.Phase, &plan); err != nil {
		return f, err
	}
	_ = json.Unmarshal([]byte(plan), &f.PlanReadIDs)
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
// waiting, running or part done is kept, and not counted; a finished one
// is replaced.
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
			INSERT INTO edition_fixes (asin, title, author, user_book_id, from_edition_id, to_edition_id, created, status, queued_at, updated_at, from_format)
			VALUES (?, ?, ?, ?, ?, ?, ?, 'queued', ?, ?, ?)
			ON CONFLICT(asin) DO UPDATE SET
				title = excluded.title, author = excluded.author, user_book_id = excluded.user_book_id,
				from_edition_id = excluded.from_edition_id, to_edition_id = excluded.to_edition_id,
				created = excluded.created, status = 'queued', message = '', moved_read_ids = '[]',
				queued_at = excluded.queued_at, updated_at = excluded.updated_at,
				from_format = excluded.from_format, phase = '', plan_read_ids = 'null'
			WHERE edition_fixes.status NOT IN ('queued', 'running', 'partial')`,
			f.ASIN, f.Title, f.Author, f.UserBookID, f.FromEditionID, f.ToEditionID, boolToInt(f.Created), at, at, f.FromFormat)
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

// StartEditionFixMove marks a running fix as moving, with the reads it
// will move, before its first write to Hardcover.
func (s *Store) StartEditionFixMove(asin string, planReadIDs []int64) error {
	if planReadIDs == nil {
		planReadIDs = []int64{}
	}
	plan, _ := json.Marshal(planReadIDs)
	res, err := s.db.Exec(`UPDATE edition_fixes SET phase = 'moving', plan_read_ids = ?, moved_read_ids = '[]', updated_at = ? WHERE asin = ? AND status = 'running' AND phase = ''`,
		string(plan), nowText(), asin)
	if err != nil {
		return fmt.Errorf("start moving %q: %w", asin, err)
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return fmt.Errorf("start moving %q: the fix is no longer waiting to move", asin)
	}
	return nil
}

// SaveEditionFixProgress records the reads confirmed moved so far.
func (s *Store) SaveEditionFixProgress(asin string, movedReadIDs []int64) error {
	if movedReadIDs == nil {
		movedReadIDs = []int64{}
	}
	moved, _ := json.Marshal(movedReadIDs)
	if _, err := s.db.Exec(`UPDATE edition_fixes SET moved_read_ids = ?, updated_at = ? WHERE asin = ?`, string(moved), nowText(), asin); err != nil {
		return fmt.Errorf("save edition fix progress %q: %w", asin, err)
	}
	return nil
}

// ResetEditionFixMove forgets that a fix started moving, once Hardcover
// shows that none of its writes took.
func (s *Store) ResetEditionFixMove(asin string) error {
	if _, err := s.db.Exec(`UPDATE edition_fixes SET phase = '', plan_read_ids = 'null', moved_read_ids = '[]', updated_at = ? WHERE asin = ?`, nowText(), asin); err != nil {
		return fmt.Errorf("reset edition fix %q: %w", asin, err)
	}
	return nil
}

// RetryEditionFix queues a part-done fix again, keeping its progress, and
// reports whether there was one.
func (s *Store) RetryEditionFix(asin string) (bool, error) {
	res, err := s.db.Exec(`UPDATE edition_fixes SET status = 'queued', message = '', updated_at = ? WHERE asin = ? AND status = 'partial'`, nowText(), asin)
	if err != nil {
		return false, fmt.Errorf("retry edition fix %q: %w", asin, err)
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// RequeueEditionFix puts a fix back in the queue, keeping its phase, plan
// and progress as they are.
func (s *Store) RequeueEditionFix(asin, message string) error {
	if _, err := s.db.Exec(`UPDATE edition_fixes SET status = 'queued', message = ?, updated_at = ? WHERE asin = ?`, message, nowText(), asin); err != nil {
		return fmt.Errorf("requeue edition fix %q: %w", asin, err)
	}
	return nil
}

// FinishEditionFix records a fix's outcome, and the reads it moved.
func (s *Store) FinishEditionFix(asin, status, message string, movedReadIDs []int64) error {
	switch status {
	case FixDone, FixPartial, FixSkipped, FixFailed, FixRestored, FixQueued:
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
// A fix that started moving keeps its phase and progress, so the worker
// reconciles it with Hardcover rather than starting over.
func (s *Store) RequeueRunningEditionFixes() (int, error) {
	res, err := s.db.Exec(`UPDATE edition_fixes SET status = 'queued', updated_at = ? WHERE status = 'running'`, nowText())
	if err != nil {
		return 0, fmt.Errorf("requeue running edition fixes: %w", err)
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// CancelEditionFixes removes the fixes still waiting that haven't written
// anything, and returns how many. A waiting fix that started moving (a
// retry, or one resumed after a restart) stays, since it holds what's
// needed to finish or put back what it already changed.
func (s *Store) CancelEditionFixes() (int, error) {
	res, err := s.db.Exec(`DELETE FROM edition_fixes WHERE status = 'queued' AND phase = ''`)
	if err != nil {
		return 0, fmt.Errorf("cancel edition fixes: %w", err)
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// ClearFinishedEditionFixes removes the fixes that were skipped, failed or
// put back. Moved and part-done books stay listed, so they can still be
// retried or put back.
func (s *Store) ClearFinishedEditionFixes() error {
	if _, err := s.db.Exec(`DELETE FROM edition_fixes WHERE status IN ('skipped', 'restored') OR (status = 'failed' AND phase = '')`); err != nil {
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
	// InsertedUserBookIDs are the library entries the app logged adding
	// for this ASIN. Only an entry whose id is among them is the app's: one
	// the user deleted and added again by hand is theirs.
	InsertedUserBookIDs []int64
	NotWanted           bool
	// FixStatus is the book's edition fix status, "" when it has none.
	FixStatus string
}

// EditionFixCandidates lists the matched books whose linked audiobook
// edition is known, in one query.
func (s *Store) EditionFixCandidates() ([]EditionFixCandidate, error) {
	rows, err := s.db.Query(`
		SELECT s.asin, s.title, s.author, s.hardcover_book_id, e.edition_id, e.slug,
		       COALESCE((SELECT GROUP_CONCAT(a.user_book_id) FROM sync_actions a WHERE a.asin = s.asin AND a.kind = 'inserted' AND a.user_book_id > 0), ''),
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
		var inserted string
		if err := rows.Scan(&c.ASIN, &c.Title, &c.Author, &c.BookID, &c.EditionID, &c.Slug, &inserted, &c.NotWanted, &c.FixStatus); err != nil {
			return nil, fmt.Errorf("scan edition fix candidate: %w", err)
		}
		for _, part := range strings.Split(inserted, ",") {
			if id, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64); err == nil {
				c.InsertedUserBookIDs = append(c.InsertedUserBookIDs, id)
			}
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
