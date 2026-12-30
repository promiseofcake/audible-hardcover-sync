package state

import (
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// EditionRecord is what the sync learned about a book's Hardcover edition
// when it matched it: which edition to use, and whether Hardcover's
// catalog links the audiobook to this Audible ASIN. Books that aren't
// ASIN-linked are offered for Hardcover's Audible import on the Editions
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
	// Dismissed hides the book from the Editions page.
	Dismissed bool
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
    updated_at TEXT NOT NULL
);`

const editionColumns = `asin, book_id, edition_id, audiobook, asin_linked, slug, title, author, cover_url, dismissed, updated_at`

func scanEdition(scan func(dest ...any) error) (EditionRecord, error) {
	var r EditionRecord
	var editionID sql.NullInt64
	var audiobook, linked, dismissed int
	var updatedAt string
	if err := scan(&r.ASIN, &r.BookID, &editionID, &audiobook, &linked, &r.Slug, &r.Title, &r.Author, &r.CoverURL, &dismissed, &updatedAt); err != nil {
		return r, err
	}
	if editionID.Valid {
		r.EditionID = &editionID.Int64
	}
	r.Audiobook, r.ASINLinked, r.Dismissed = audiobook != 0, linked != 0, dismissed != 0
	r.UpdatedAt, _ = time.Parse(time.RFC3339, updatedAt)
	return r, nil
}

// SetEdition saves r. r.Dismissed true dismisses the book; otherwise a book
// matched to the same Hardcover book keeps its Dismissed choice, and a new
// book clears it.
func (s *Store) SetEdition(r EditionRecord) error {
	_, err := s.db.Exec(`
		INSERT INTO book_editions (`+editionColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(asin) DO UPDATE SET
			dismissed = CASE WHEN excluded.dismissed = 1 THEN 1 WHEN book_editions.book_id = excluded.book_id THEN book_editions.dismissed ELSE 0 END,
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
		r.Title, r.Author, r.CoverURL, boolToInt(r.Dismissed), time.Now().Format(time.RFC3339))
	if err != nil {
		return fmt.Errorf("set edition %q: %w", r.ASIN, err)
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
// isn't linked to their Audible ASIN, and that the user hasn't dismissed.
// Only books still matched to the recorded Hardcover book are listed.
func (s *Store) ListMissingAudio() ([]EditionRecord, error) {
	rows, err := s.db.Query(`
		SELECT ` + prefixed("e.", editionColumns) + `
		FROM book_editions e JOIN sync_state s ON s.asin = e.asin
		WHERE e.asin_linked = 0 AND e.dismissed = 0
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
	return nil
}

func prefixed(prefix, columns string) string {
	cols := strings.Split(columns, ",")
	for i, c := range cols {
		cols[i] = prefix + strings.TrimSpace(c)
	}
	return strings.Join(cols, ", ")
}
