package hardcover

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

const dateLayout = "2006-01-02"

// DateZone is the time zone an instant is read in to get the calendar
// date Hardcover stores: the server's own (the TZ setting). Every date the
// app writes, from a sync or a fix, goes through CalendarDate, so the same
// Audible timestamp always gives the same day. Tests may swap it.
var DateZone = time.Local

// CalendarDate is the date Hardcover stores for the instant t: its day in
// DateZone, whatever zone t carries.
func CalendarDate(t time.Time) string {
	return t.In(DateZone).Format(dateLayout)
}

// WriteDays are the dates a write made at t can leave on Hardcover when
// Hardcover picks the date itself: t's day in UTC and in DateZone.
func WriteDays(t time.Time) []string {
	utc, local := t.UTC().Format(dateLayout), CalendarDate(t)
	if utc == local {
		return []string{utc}
	}
	return []string{utc, local}
}

// StartRead opens a new read on a user_book for a re-listen, starting on
// startedAt at progress p, and returns its id.
//
// insert_user_book_read always creates a new row, so a lost response would
// otherwise produce a duplicate read on the next sync. Before inserting,
// StartRead adopts any open read (no finish date) that started on or after
// startedAt's date.
func (c *Client) StartRead(ctx context.Context, userBookID int64, startedAt time.Time, p Progress) (int64, error) {
	day := CalendarDate(startedAt)

	var found struct {
		Reads []struct {
			ID int64 `json:"id"`
		} `json:"user_book_reads"`
	}
	q := `query OpenRead($userBookID: Int!, $since: date!) {
		user_book_reads(where: {user_book_id: {_eq: $userBookID}, finished_at: {_is_null: true}, started_at: {_gte: $since}},
			order_by: {id: desc}, limit: 1) { id }
	}`
	if err := c.do(ctx, q, map[string]any{"userBookID": userBookID, "since": day}, &found); err != nil {
		return 0, fmt.Errorf("find open user_book_read: %w", err)
	}
	if len(found.Reads) > 0 {
		return found.Reads[0].ID, nil
	}

	return c.insertRead(ctx, userBookID, map[string]any{"started_at": day, p.field(): p.Amount})
}

// insertRead adds a read to a user_book and returns its id. Like every read
// mutation, it reports failures in its own "error" field with an HTTP 200,
// so that field is checked as well as GraphQL errors.
func (c *Client) insertRead(ctx context.Context, userBookID int64, read map[string]any) (int64, error) {
	var out struct {
		Result mutationResult `json:"insert_user_book_read"`
	}
	m := `mutation InsertUserBookRead($userBookID: Int!, $read: DatesReadInput!) {
		insert_user_book_read(user_book_id: $userBookID, user_book_read: $read) { id error }
	}`
	if err := c.do(ctx, m, map[string]any{"userBookID": userBookID, "read": read}, &out); err != nil {
		return 0, fmt.Errorf("insert user_book_read: %w", err)
	}
	if err := out.Result.err("insert user_book_read"); err != nil {
		return 0, err
	}
	return out.Result.ID, nil
}

// UpdateReadProgress sets the progress of one read. Other fields of the
// read are left as they are.
func (c *Client) UpdateReadProgress(ctx context.Context, readID int64, p Progress) error {
	return c.updateRead(ctx, readID, map[string]any{p.field(): p.Amount})
}

// FinishRead sets a read's finish date. Hardcover then fills its progress
// and bumps the user_book's read_count and last_read_date itself.
func (c *Client) FinishRead(ctx context.Context, readID int64, finishedAt time.Time) error {
	return c.updateRead(ctx, readID, map[string]any{"finished_at": CalendarDate(finishedAt)})
}

func (c *Client) updateRead(ctx context.Context, readID int64, object map[string]any) error {
	var out struct {
		Result mutationResult `json:"update_user_book_read"`
	}
	q := `mutation UpdateRead($id: Int!, $object: DatesReadInput!) {
		update_user_book_read(id: $id, object: $object) { id error }
	}`
	if err := c.do(ctx, q, map[string]any{"id": readID, "object": object}, &out); err != nil {
		return fmt.Errorf("update user_book_read: %w", err)
	}
	return out.Result.err("update user_book_read")
}

// Entry is a library entry as a mutation's response describes it, which is
// current even where a listing right after still lags.
type Entry struct {
	ID    int64
	Reads []Read // nil when the mutation returned no user_book
	Slug  string // the book's page name on hardcover.app
}

// ReadIDs lists the ids of the entry's reads.
func (e Entry) ReadIDs() []int64 {
	return readIDsOf(e.Reads)
}

func readIDsOf(reads []Read) []int64 {
	ids := make([]int64, len(reads))
	for i, r := range reads {
		ids[i] = r.ID
	}
	return ids
}

// entryFields selects what entryJSON decodes.
const entryFields = `book { slug } edition { audio_seconds pages } user_book_reads { ` + readFields + ` }`

// entryJSON is the user_book a mutation returns.
type entryJSON struct {
	Book    *bookJSON    `json:"book"`
	Edition *editionJSON `json:"edition"`
	Reads   []readJSON   `json:"user_book_reads"`
}

// entry converts u, the response for user_book id; only the id is known
// when the mutation returned no user_book.
func (u *entryJSON) entry(id int64) Entry {
	if u == nil {
		return Entry{ID: id}
	}
	return Entry{ID: id, Reads: toReads(u.Reads, u.Edition.length()), Slug: u.Book.slug()}
}

// bookJSON is a book as Hardcover returns it.
type bookJSON struct {
	Slug *string `json:"slug"`
}

func (b *bookJSON) slug() string {
	if b == nil || b.Slug == nil {
		return ""
	}
	return *b.Slug
}

// UpdateUserBookStatus changes an existing library entry's status, and
// optionally its rating, finish date (user_date) and edition. Like the read
// mutations, update_user_book reports failures in its own "error" field.
// It returns the entry from the response, which (checked live on
// 2026-11-08 and 2026-12-07) already holds the read Hardcover adds when a
// book moves to Read or Currently Reading, and the new edition's length.
func (c *Client) UpdateUserBookStatus(ctx context.Context, userBookID int64, statusID int, rating *int, userDate *time.Time, editionID *int64) (Entry, error) {
	object := map[string]any{"status_id": statusID}
	if rating != nil {
		object["rating"] = *rating
	}
	if userDate != nil {
		object["user_date"] = CalendarDate(*userDate)
	}
	if editionID != nil {
		object["edition_id"] = *editionID
	}
	var out struct {
		Result struct {
			mutationResult
			UserBook *entryJSON `json:"user_book"`
		} `json:"update_user_book"`
	}
	m := `mutation UpdateUserBookStatus($id: Int!, $object: UserBookUpdateInput!) {
		update_user_book(id: $id, object: $object) { id error user_book { ` + entryFields + ` } }
	}`
	if err := c.do(ctx, m, map[string]any{"id": userBookID, "object": object}, &out); err != nil {
		return Entry{}, fmt.Errorf("update user_book: %w", err)
	}
	if err := out.Result.err("update user_book"); err != nil {
		return Entry{}, err
	}
	return out.Result.UserBook.entry(userBookID), nil
}

// ClearFinishDate removes the finish date from a user_book's newest read.
// Hardcover fills in today's date when a book is added as Read without
// one, which is wrong for a book whose finish date is unknown.
func (c *Client) ClearFinishDate(ctx context.Context, userBookID int64) error {
	reads, _, err := c.listReads(ctx, userBookID)
	if err != nil || len(reads) == 0 {
		return err
	}
	return c.updateRead(ctx, reads[0].ID, map[string]any{"finished_at": nil})
}

// SetReadDates sets one read's start and finish dates; nil clears one.
// The read's progress and edition stay as they are.
func (c *Client) SetReadDates(ctx context.Context, readID int64, startedAt, finishedAt *time.Time) error {
	return c.updateRead(ctx, readID, map[string]any{"started_at": dateOrNil(startedAt), "finished_at": dateOrNil(finishedAt)})
}

// SetReadDateStrings is SetReadDates with dates as Hardcover writes them
// (YYYY-MM-DD); "" clears one.
func (c *Client) SetReadDateStrings(ctx context.Context, readID int64, startedAt, finishedAt string) error {
	return c.updateRead(ctx, readID, map[string]any{"started_at": stringOrNil(startedAt), "finished_at": stringOrNil(finishedAt)})
}

func dateOrNil(t *time.Time) any {
	if t == nil {
		return nil
	}
	return CalendarDate(*t)
}

func stringOrNil(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// ReadDates is one read's start and finish dates as YYYY-MM-DD, "" when
// it has none.
type ReadDates struct {
	ID         int64
	UserBookID int64
	StartedAt  string
	FinishedAt string
}

// day keeps the date part of a date or timestamp Hardcover returns.
func day(s *string) string {
	if s == nil {
		return ""
	}
	if len(*s) >= 10 {
		return (*s)[:10]
	}
	return *s
}

// ReadDatesFor returns the dates of the given reads, by id. A read that
// no longer exists is left out.
func (c *Client) ReadDatesFor(ctx context.Context, readIDs []int64) (map[int64]ReadDates, error) {
	out := map[int64]ReadDates{}
	for start := 0; start < len(readIDs); start += 200 {
		ids := readIDs[start:min(start+200, len(readIDs))]
		var res struct {
			Reads []struct {
				ID         int64   `json:"id"`
				UserBookID int64   `json:"user_book_id"`
				StartedAt  *string `json:"started_at"`
				FinishedAt *string `json:"finished_at"`
			} `json:"user_book_reads"`
		}
		q := `query ReadDates($ids: [Int!]!) {
			user_book_reads(where: {id: {_in: $ids}}) { id user_book_id started_at finished_at }
		}`
		if err := c.do(ctx, q, map[string]any{"ids": ids}, &res); err != nil {
			return nil, fmt.Errorf("fetch read dates: %w", err)
		}
		for _, r := range res.Reads {
			out[r.ID] = ReadDates{ID: r.ID, UserBookID: r.UserBookID, StartedAt: day(r.StartedAt), FinishedAt: day(r.FinishedAt)}
		}
	}
	return out, nil
}

// ClearReadFinishDate removes the finish date from one read. Callers that
// have the read id from a mutation response use it instead of
// ClearFinishDate, whose lookup can miss a read Hardcover just added.
func (c *Client) ClearReadFinishDate(ctx context.Context, readID int64) error {
	return c.updateRead(ctx, readID, map[string]any{"finished_at": nil})
}

// ReadIDs returns the ids of every read on a user_book.
func (c *Client) ReadIDs(ctx context.Context, userBookID int64) ([]int64, error) {
	var out struct {
		Reads []struct {
			ID int64 `json:"id"`
		} `json:"user_book_reads"`
	}
	q := `query ReadIDs($id: Int!) {
		user_book_reads(where: {user_book_id: {_eq: $id}}) { id }
	}`
	if err := c.do(ctx, q, map[string]any{"id": userBookID}, &out); err != nil {
		return nil, fmt.Errorf("list user_book_reads: %w", err)
	}
	ids := make([]int64, len(out.Reads))
	for i, r := range out.Reads {
		ids[i] = r.ID
	}
	return ids, nil
}

// UserBookDetails is what a library entry holds beyond its status: the
// data Remove would take with it.
type UserBookDetails struct {
	Rating    *float64
	HasReview bool
	HasNotes  bool
	EditionID *int64
	ReadIDs   []int64
}

// UserBookDetails returns the rating, review, notes, edition and read ids
// of one library entry, or nil when the entry no longer exists.
func (c *Client) UserBookDetails(ctx context.Context, userBookID int64) (*UserBookDetails, error) {
	var out struct {
		Books []struct {
			Rating       *float64 `json:"rating"`
			HasReview    bool     `json:"has_review"`
			PrivateNotes *string  `json:"private_notes"`
			EditionID    *int64   `json:"edition_id"`
			Reads        []struct {
				ID int64 `json:"id"`
			} `json:"user_book_reads"`
		} `json:"user_books"`
	}
	q := `query UserBookDetails($id: Int!) {
		user_books(where: {id: {_eq: $id}}) { rating has_review private_notes edition_id user_book_reads { id } }
	}`
	if err := c.do(ctx, q, map[string]any{"id": userBookID}, &out); err != nil {
		return nil, fmt.Errorf("fetch user_book details: %w", err)
	}
	if len(out.Books) == 0 {
		return nil, nil
	}
	b := out.Books[0]
	d := &UserBookDetails{
		Rating:    b.Rating,
		HasReview: b.HasReview,
		HasNotes:  b.PrivateNotes != nil && *b.PrivateNotes != "",
		EditionID: b.EditionID,
		ReadIDs:   make([]int64, len(b.Reads)),
	}
	for i, r := range b.Reads {
		d.ReadIDs[i] = r.ID
	}
	return d, nil
}

// DeleteUserBook removes a library entry and, with it, its reads. Deleting
// an entry that is already gone succeeds.
func (c *Client) DeleteUserBook(ctx context.Context, userBookID int64) error {
	return c.deleteByID(ctx, "delete_user_book", userBookID)
}

// DeleteRead removes one read. Deleting a read that is already gone
// succeeds.
func (c *Client) DeleteRead(ctx context.Context, readID int64) error {
	return c.deleteByID(ctx, "delete_user_book_read", readID)
}

// deleteByID runs a delete mutation. The delete results have no "error"
// field: a failure surfaces as a GraphQL error, and a missing id still
// returns success. The returned id is ignored because its type varies
// (delete_user_book sends a string, delete_user_book_read a number).
func (c *Client) deleteByID(ctx context.Context, mutation string, id int64) error {
	var out map[string]json.RawMessage
	m := fmt.Sprintf(`mutation Delete($id: Int!) { %s(id: $id) { id } }`, mutation)
	if err := c.do(ctx, m, map[string]any{"id": id}, &out); err != nil {
		return fmt.Errorf("%s: %w", mutation, err)
	}
	return nil
}

// ReadEdition is one read of a library entry and the edition it was read
// in (nil when it names none).
type ReadEdition struct {
	ID        int64
	EditionID *int64
}

// EntryEditions returns a library entry's edition and each of its reads'
// editions, or nil when the entry no longer exists.
func (c *Client) EntryEditions(ctx context.Context, userBookID int64) (editionID *int64, reads []ReadEdition, found bool, err error) {
	var out struct {
		Books []struct {
			EditionID *int64 `json:"edition_id"`
			Reads     []struct {
				ID        int64  `json:"id"`
				EditionID *int64 `json:"edition_id"`
			} `json:"user_book_reads"`
		} `json:"user_books"`
	}
	q := `query EntryEditions($id: Int!) {
		user_books(where: {id: {_eq: $id}}) { edition_id user_book_reads { id edition_id } }
	}`
	if err := c.do(ctx, q, map[string]any{"id": userBookID}, &out); err != nil {
		return nil, nil, false, fmt.Errorf("fetch user_book editions: %w", err)
	}
	if len(out.Books) == 0 {
		return nil, nil, false, nil
	}
	b := out.Books[0]
	for _, r := range b.Reads {
		reads = append(reads, ReadEdition{ID: r.ID, EditionID: r.EditionID})
	}
	return b.EditionID, reads, true, nil
}

// SetEntryEdition changes only a library entry's edition: its status,
// rating and dates stay as they are.
func (c *Client) SetEntryEdition(ctx context.Context, userBookID, editionID int64) error {
	var out struct {
		Result mutationResult `json:"update_user_book"`
	}
	m := `mutation SetEntryEdition($id: Int!, $object: UserBookUpdateInput!) {
		update_user_book(id: $id, object: $object) { id error }
	}`
	if err := c.do(ctx, m, map[string]any{"id": userBookID, "object": map[string]any{"edition_id": editionID}}, &out); err != nil {
		return fmt.Errorf("update user_book edition: %w", err)
	}
	return out.Result.err("update user_book edition")
}

// SetReadEdition changes only the edition one read was read in.
func (c *Client) SetReadEdition(ctx context.Context, readID, editionID int64) error {
	return c.updateRead(ctx, readID, map[string]any{"edition_id": editionID})
}
