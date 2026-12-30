package state

// Test hooks: tests in other packages (sync, app) need these, so they
// can't live in a _test.go file. Nothing outside tests calls them.

import (
	"fmt"
	"time"
)

// AgeEditionForTest moves asin's edition record back by age, for tests of
// record refreshes in other packages.
func (s *Store) AgeEditionForTest(asin string, age time.Duration) error {
	if _, err := s.db.Exec(`UPDATE book_editions SET updated_at = ? WHERE asin = ?`,
		time.Now().Add(-age).UTC().Format(time.RFC3339), asin); err != nil {
		return fmt.Errorf("age edition %q: %w", asin, err)
	}
	return nil
}

// HoldWriteLockForTest opens a write transaction, as a sync saving a book
// does, and holds it until release is called. For tests in other packages.
func (s *Store) HoldWriteLockForTest() (release func(), err error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`UPDATE review_books SET title = title`); err != nil {
		tx.Rollback()
		return nil, err
	}
	return func() { tx.Commit() }, nil
}
