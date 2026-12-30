package state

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
