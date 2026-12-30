package state

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// EditionRecord is what the sync learned about a book's Hardcover edition
// when it matched it: which edition to use, and whether Hardcover's
// catalog links the audiobook to this Audible ASIN. Books that aren't
// ASIN-linked are offered for Hardcover's Audible import on the Needs you
// page, which fills in the missing audiobook edition.
type EditionRecord struct {
	ASIN      string
	BookID    int64
	EditionID *int64
	// Audiobook reports that EditionID is an audiobook edition.
	Audiobook bool
	// ASINLinked reports that an audiobook edition on Hardcover carries
	// the ASIN.
	ASINLinked bool
	Slug       string
	Title      string
	Author     string
	CoverURL   string
	// Dismissed means the user hid the book from the Needs you page.
	Dismissed bool
	// Imported means Hardcover's Audible import already ran for the book
	// and succeeded, linked or not; the Needs you page doesn't offer it
	// again.
	Imported  bool
	UpdatedAt time.Time
}

// editionsSchema lives apart from sync_state, whose Upsert rewrites whole
// rows from callers that don't know about editions.
const editionsSchema = `
CREATE TABLE IF NOT EXISTS book_editions (
    asin TEXT PRIMARY KEY,
    book_id INTEGER NOT NULL,
    edition_id INTEGER,
    audiobook INTEGER NOT NULL DEFAULT 0,
    asin_linked INTEGER NOT NULL DEFAULT 0,
    slug TEXT NOT NULL DEFAULT '',
    title TEXT NOT NULL DEFAULT '',
    author TEXT NOT NULL DEFAULT '',
    cover_url TEXT NOT NULL DEFAULT '',
    dismissed INTEGER NOT NULL DEFAULT 0,
    updated_at TEXT NOT NULL,
    imported INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS pending_imports (
    asin TEXT PRIMARY KEY,
    book_id INTEGER,
    started_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS import_conflicts (
    asin TEXT PRIMARY KEY,
    book_id INTEGER,
    edition_id INTEGER,
    slug TEXT NOT NULL DEFAULT '',
    reason TEXT NOT NULL DEFAULT '',
    at TEXT NOT NULL
);`

const editionColumns = `asin, book_id, edition_id, audiobook, asin_linked, slug, title, author, cover_url, dismissed, updated_at, imported`

func scanEdition(scan func(dest ...any) error) (EditionRecord, error) {
	var r EditionRecord
	var editionID sql.NullInt64
	var audiobook, linked, dismissed, imported int
	var updatedAt string
	if err := scan(&r.ASIN, &r.BookID, &editionID, &audiobook, &linked, &r.Slug, &r.Title, &r.Author, &r.CoverURL, &dismissed, &updatedAt, &imported); err != nil {
		return r, err
	}
	if editionID.Valid {
		r.EditionID = &editionID.Int64
	}
	r.Audiobook, r.ASINLinked, r.Dismissed, r.Imported = audiobook != 0, linked != 0, dismissed != 0, imported != 0
	r.UpdatedAt, _ = time.Parse(time.RFC3339, updatedAt)
	return r, nil
}

// execer is a *sql.DB or a *sql.Tx.
type execer interface {
	Exec(query string, args ...any) (sql.Result, error)
}

// SetEdition saves r. Dismissed and Imported true set those marks;
// otherwise a book matched to the same Hardcover book keeps them, and a
// new book clears them.
func (s *Store) SetEdition(r EditionRecord) error {
	return setEdition(s.db, r)
}

func setEdition(db execer, r EditionRecord) error {
	_, err := db.Exec(`
		INSERT INTO book_editions (`+editionColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(asin) DO UPDATE SET
			dismissed = CASE WHEN excluded.dismissed = 1 THEN 1 WHEN book_editions.book_id = excluded.book_id THEN book_editions.dismissed ELSE 0 END,
			imported = CASE WHEN excluded.imported = 1 THEN 1 WHEN book_editions.book_id = excluded.book_id THEN book_editions.imported ELSE 0 END,
			book_id = excluded.book_id,
			edition_id = excluded.edition_id,
			audiobook = excluded.audiobook,
			asin_linked = excluded.asin_linked,
			slug = CASE WHEN excluded.slug = '' AND book_editions.book_id = excluded.book_id THEN book_editions.slug ELSE excluded.slug END,
			title = CASE WHEN excluded.title = '' THEN book_editions.title ELSE excluded.title END,
			author = CASE WHEN excluded.author = '' THEN book_editions.author ELSE excluded.author END,
			cover_url = CASE WHEN excluded.cover_url = '' THEN book_editions.cover_url ELSE excluded.cover_url END,
			updated_at = excluded.updated_at`,
		r.ASIN, r.BookID, r.EditionID, boolToInt(r.Audiobook), boolToInt(r.ASINLinked), r.Slug,
		r.Title, r.Author, r.CoverURL, boolToInt(r.Dismissed), time.Now().UTC().Format(time.RFC3339), boolToInt(r.Imported))
	if err != nil {
		return fmt.Errorf("set edition %q: %w", r.ASIN, err)
	}
	return nil
}

// ErrMatchChanged means a book's match changed while an import ran, so the
// import's result wasn't saved over it.
var ErrMatchChanged = errors.New("the book's match changed meanwhile")

// MatchImported saves the outcome of a successful Audible import in one
// transaction: asin is matched to bookID and rec is saved, and its pending
// import is cleared. Only the match columns of sync_state change, so
// progress and status a sync wrote meanwhile are kept; clearStatus clears
// the status so the next sync writes a new match, as a manual match does.
// It returns ErrMatchChanged, and saves nothing, when the book is no longer
// matched to expectBookID (nil: unmatched) as it was when the import began.
func (s *Store) MatchImported(asin string, expectBookID *int64, bookID int64, clearStatus bool, rec EditionRecord) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin import save: %w", err)
	}
	defer tx.Rollback()
	res, err := tx.Exec(`
		UPDATE sync_state SET
			hardcover_book_id = ?, unmatched = 0, notified_unmatched = 0,
			status = CASE WHEN ? THEN '' ELSE status END,
			updated_at = ?
		WHERE asin = ? AND hardcover_book_id IS ?`,
		bookID, boolToInt(clearStatus), time.Now().UTC().Format(time.RFC3339), asin, expectBookID)
	if err != nil {
		return fmt.Errorf("save import match %q: %w", asin, err)
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return ErrMatchChanged
	}
	rec.ASIN, rec.BookID = asin, bookID
	if err := setEdition(tx, rec); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM pending_imports WHERE asin = ?`, asin); err != nil {
		return fmt.Errorf("clear pending import %q: %w", asin, err)
	}
	if _, err := tx.Exec(`DELETE FROM import_conflicts WHERE asin = ?`, asin); err != nil {
		return fmt.Errorf("clear import conflict %q: %w", asin, err)
	}
	return tx.Commit()
}

// PendingImport is an Audible import Hardcover was still fetching, and the
// book it was anchored to (nil: none), so a later check uses the same one.
type PendingImport struct {
	ASIN      string
	BookID    *int64
	StartedAt time.Time
}

// SetPendingImport records that asin's import is still pending.
func (s *Store) SetPendingImport(asin string, bookID *int64) error {
	_, err := s.db.Exec(`
		INSERT INTO pending_imports (asin, book_id, started_at) VALUES (?, ?, ?)
		ON CONFLICT(asin) DO UPDATE SET book_id = excluded.book_id`,
		asin, bookID, time.Now().UTC().Format(time.RFC3339))
	if err != nil {
		return fmt.Errorf("set pending import %q: %w", asin, err)
	}
	return nil
}

// PendingImport returns asin's pending import, nil when there is none.
func (s *Store) PendingImport(asin string) (*PendingImport, error) {
	var p PendingImport
	var bookID sql.NullInt64
	var started string
	err := s.db.QueryRow(`SELECT asin, book_id, started_at FROM pending_imports WHERE asin = ?`, asin).Scan(&p.ASIN, &bookID, &started)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get pending import %q: %w", asin, err)
	}
	if bookID.Valid {
		p.BookID = &bookID.Int64
	}
	p.StartedAt, _ = time.Parse(time.RFC3339, started)
	return &p, nil
}

// ClearPendingImport forgets asin's pending import.
func (s *Store) ClearPendingImport(asin string) error {
	if _, err := s.db.Exec(`DELETE FROM pending_imports WHERE asin = ?`, asin); err != nil {
		return fmt.Errorf("clear pending import %q: %w", asin, err)
	}
	return nil
}

// Edition returns asin's edition record, nil when there is none.
func (s *Store) Edition(asin string) (*EditionRecord, error) {
	r, err := scanEdition(s.db.QueryRow(`SELECT `+editionColumns+` FROM book_editions WHERE asin = ?`, asin).Scan)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get edition %q: %w", asin, err)
	}
	return &r, nil
}

// ListMissingAudio lists matched books whose Hardcover audiobook edition
// isn't linked to their Audible ASIN, that weren't imported already and
// that the user hasn't dismissed.
// Only books still matched to the recorded Hardcover book are listed.
func (s *Store) ListMissingAudio() ([]EditionRecord, error) {
	rows, err := s.db.Query(`
		SELECT ` + prefixed("e.", editionColumns) + `
		FROM book_editions e JOIN sync_state s ON s.asin = e.asin
		WHERE e.asin_linked = 0 AND e.dismissed = 0 AND e.imported = 0
		  AND s.unmatched = 0 AND s.hardcover_book_id = e.book_id
		ORDER BY e.title`)
	if err != nil {
		return nil, fmt.Errorf("list missing audiobook editions: %w", err)
	}
	defer rows.Close()
	var out []EditionRecord
	for rows.Next() {
		r, err := scanEdition(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("scan edition row: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// DismissEdition hides asin from ListMissingAudio until it is matched to
// another book.
func (s *Store) DismissEdition(asin string) error {
	if _, err := s.db.Exec(`UPDATE book_editions SET dismissed = 1 WHERE asin = ?`, asin); err != nil {
		return fmt.Errorf("dismiss edition %q: %w", asin, err)
	}
	return nil
}

// ForgetEdition deletes asin's edition record. A missing row is not an error.
func (s *Store) ForgetEdition(asin string) error {
	if _, err := s.db.Exec(`DELETE FROM book_editions WHERE asin = ?`, asin); err != nil {
		return fmt.Errorf("forget edition %q: %w", asin, err)
	}
	if err := s.ClearImportConflict(asin); err != nil {
		return err
	}
	return s.ClearPendingImport(asin)
}

// ImportConflict is an Audible import that Hardcover put somewhere other
// than an audiobook edition of the right book. It is kept so a second
// press checks where things stand instead of importing again.
type ImportConflict struct {
	ASIN      string
	BookID    *int64
	EditionID *int64
	Slug      string
	Reason    string
	At        time.Time
}

// SetImportConflict records where asin's import landed.
func (s *Store) SetImportConflict(c ImportConflict) error {
	_, err := s.db.Exec(`
		INSERT INTO import_conflicts (asin, book_id, edition_id, slug, reason, at) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(asin) DO UPDATE SET book_id = excluded.book_id, edition_id = excluded.edition_id,
			slug = excluded.slug, reason = excluded.reason, at = excluded.at`,
		c.ASIN, c.BookID, c.EditionID, c.Slug, c.Reason, time.Now().UTC().Format(time.RFC3339))
	if err != nil {
		return fmt.Errorf("set import conflict %q: %w", c.ASIN, err)
	}
	return nil
}

// ImportConflictFor returns asin's recorded import conflict, nil when
// there is none.
func (s *Store) ImportConflictFor(asin string) (*ImportConflict, error) {
	c := ImportConflict{ASIN: asin}
	var bookID, editionID sql.NullInt64
	var at string
	err := s.db.QueryRow(`SELECT book_id, edition_id, slug, reason, at FROM import_conflicts WHERE asin = ?`, asin).
		Scan(&bookID, &editionID, &c.Slug, &c.Reason, &at)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get import conflict %q: %w", asin, err)
	}
	if bookID.Valid {
		c.BookID = &bookID.Int64
	}
	if editionID.Valid {
		c.EditionID = &editionID.Int64
	}
	c.At, _ = time.Parse(time.RFC3339, at)
	return &c, nil
}

// RecordImportConflict records where asin's import landed and forgets its
// pending import, in one transaction, so a crash between the two can't
// leave the import pending (checked forever) or the conflict lost.
func (s *Store) RecordImportConflict(c ImportConflict) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("record import conflict %q: %w", c.ASIN, err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`
		INSERT INTO import_conflicts (asin, book_id, edition_id, slug, reason, at) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(asin) DO UPDATE SET book_id = excluded.book_id, edition_id = excluded.edition_id,
			slug = excluded.slug, reason = excluded.reason, at = excluded.at`,
		c.ASIN, c.BookID, c.EditionID, c.Slug, c.Reason, time.Now().UTC().Format(time.RFC3339)); err != nil {
		return fmt.Errorf("record import conflict %q: %w", c.ASIN, err)
	}
	if _, err := tx.Exec(`DELETE FROM pending_imports WHERE asin = ?`, c.ASIN); err != nil {
		return fmt.Errorf("clear pending import %q: %w", c.ASIN, err)
	}
	return tx.Commit()
}

// PendingImportASINs returns the ASINs with a pending import, for a list
// that marks them, in one query.
func (s *Store) PendingImportASINs() (map[string]bool, error) {
	rows, err := s.db.Query(`SELECT asin FROM pending_imports`)
	if err != nil {
		return nil, fmt.Errorf("list pending imports: %w", err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var asin string
		if err := rows.Scan(&asin); err != nil {
			return nil, fmt.Errorf("list pending imports: %w", err)
		}
		out[asin] = true
	}
	return out, rows.Err()
}

// ClearImportConflict forgets asin's import conflict.
func (s *Store) ClearImportConflict(asin string) error {
	if _, err := s.db.Exec(`DELETE FROM import_conflicts WHERE asin = ?`, asin); err != nil {
		return fmt.Errorf("clear import conflict %q: %w", asin, err)
	}
	return nil
}

func prefixed(prefix, columns string) string {
	cols := strings.Split(columns, ",")
	for i, c := range cols {
		cols[i] = prefix + strings.TrimSpace(c)
	}
	return strings.Join(cols, ", ")
}
