package hardcover

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Errors from ImportAudible and CheckAudibleImport.
var (
	// ErrInsufficientScope means the token lacks a scope the request needs.
	// For the Audible import that is write:catalog:append, which Hardcover's
	// "E-reader / sync client" preset may not include.
	ErrInsufficientScope = errors.New("hardcover token is missing a scope")
	// ErrImportFailed means Hardcover couldn't import the ASIN, for example
	// because Audible has no such book.
	ErrImportFailed = errors.New("hardcover audible import failed")
	// ErrImportConflict means the import landed somewhere other than asked:
	// on another book, or on an edition that isn't an audiobook (Hardcover
	// can attach an ISBN-shaped ASIN to the print edition with that ISBN).
	// Nothing should be saved from it.
	ErrImportConflict = errors.New("hardcover audible import returned another book or edition")
)

// ImportConflict is an ErrImportConflict that says where the import
// landed, so the user can look at that book on hardcover.app. BookID and
// Slug are zero when Hardcover didn't say.
type ImportConflict struct {
	Reason    string
	BookID    int64
	EditionID int64
	Slug      string
}

func (e *ImportConflict) Error() string { return ErrImportConflict.Error() + ": " + e.Reason }

// Is makes errors.Is(err, ErrImportConflict) hold.
func (e *ImportConflict) Is(target error) bool { return target == ErrImportConflict }

// AudibleImport is the outcome of Hardcover's import of an Audible ASIN.
// Pending means Hardcover is still fetching it: check again later with
// CheckAudibleImport, without importing again.
type AudibleImport struct {
	Status    string
	Pending   bool
	BookID    int64
	EditionID int64
	Slug      string
	// Linked reports that Hardcover's Audible link for the ASIN points at
	// EditionID. Hardcover can reuse an edition without adding the link;
	// the edition is still right, but future ASIN lookups won't find it.
	Linked bool
}

// importWait bounds how long ImportAudible waits for a pending import, and
// importPoll how often it checks. Each check is one request, paced by the
// limiter like any other.
var (
	importWait = 30 * time.Second
	importPoll = 4 * time.Second
)

// ImportAudible asks Hardcover to import the Audible audiobook asin (US
// marketplace) through its own Audible integration (upsert_book with the
// Audible platform), which fills in the audiobook edition's title,
// narrators, length and cover from Audible. With bookID set, the edition is
// added to (or linked on) that existing book, which avoids a duplicate
// book; without it Hardcover finds or creates the book itself.
//
// This writes to Hardcover's shared catalog and needs a token with the
// write:catalog:append scope (ErrInsufficientScope otherwise). Only call it
// when the user asked for the import. The result is verified with a fresh
// read of the edition before it is returned.
func (c *Client) ImportAudible(ctx context.Context, asin string, bookID *int64) (AudibleImport, error) {
	asin = strings.ToUpper(strings.TrimSpace(asin))
	if !validASIN(asin) {
		return AudibleImport{}, fmt.Errorf("%w: %q is not an Audible ASIN", ErrImportFailed, asin)
	}
	book := map[string]any{"external_id": AudibleExternalID(asin), "platform_id": AudiblePlatformID}
	if bookID != nil {
		book["book_id"] = *bookID
	}
	var out struct {
		UpsertBook struct {
			Status    string              `json:"status"`
			Book      *struct{ ID int64 } `json:"book"`
			EditionID *int64              `json:"edition_id"`
			Edition   *matchedEditionJSON `json:"edition"`
			Errors    []string            `json:"errors"`
		} `json:"upsert_book"`
	}
	mutation := `mutation ImportAudible($book: CreateBookFromPlatformInput!) {
		upsert_book(book: $book) {
			status
			book { id }
			edition_id
			edition { id book_id reading_format_id }
			errors
		}
	}`
	if err := c.do(ctx, mutation, map[string]any{"book": book}, &out); err != nil {
		return AudibleImport{}, fmt.Errorf("import audible %s: %w", asin, err)
	}
	up := out.UpsertBook
	if len(up.Errors) > 0 {
		return AudibleImport{}, fmt.Errorf("%w: %s", ErrImportFailed, strings.Join(up.Errors, "; "))
	}
	status := strings.ToLower(strings.TrimSpace(up.Status))
	if status == "failed" || status == "not_found" {
		return AudibleImport{}, fmt.Errorf("%w: Hardcover reported %s", ErrImportFailed, status)
	}
	if up.Book != nil && bookID != nil && up.Book.ID != 0 && up.Book.ID != *bookID {
		if found, ok, err := c.FindAudibleEdition(ctx, asin, bookID); err == nil && ok {
			return found, nil
		}
		return AudibleImport{}, &ImportConflict{Reason: fmt.Sprintf("asked for book %d, got book %d", *bookID, up.Book.ID), BookID: up.Book.ID}
	}
	editionID := int64(0)
	if up.EditionID != nil {
		editionID = *up.EditionID
	} else if up.Edition != nil {
		editionID = up.Edition.ID
	}
	if editionID != 0 && status != "fetching" {
		return c.verifyImportedEdition(ctx, asin, status, editionID, bookID)
	}
	if !knownImportStatus(status) {
		return AudibleImport{}, fmt.Errorf("%w: Hardcover answered with an unexpected import status %q", ErrImportFailed, up.Status)
	}

	// Still fetching: wait a little for it to finish.
	deadline := time.Now().Add(importWait)
	for time.Now().Before(deadline) {
		timer := time.NewTimer(importPoll)
		select {
		case <-ctx.Done():
			timer.Stop()
			return AudibleImport{}, ctx.Err()
		case <-timer.C:
		}
		res, err := c.CheckAudibleImport(ctx, asin, bookID)
		if err != nil || !res.Pending {
			return res, err
		}
	}
	return AudibleImport{Status: "fetching", Pending: true}, nil
}

// CheckAudibleImport reads where Hardcover's import of asin stands, without
// importing again. It is read-only.
func (c *Client) CheckAudibleImport(ctx context.Context, asin string, bookID *int64) (AudibleImport, error) {
	asin = strings.ToUpper(strings.TrimSpace(asin))
	externalID := AudibleExternalID(asin)
	var out struct {
		Statuses []struct {
			Status     string `json:"status"`
			BookID     *int64 `json:"book_id"`
			EditionID  *int64 `json:"edition_id"`
			ExternalID string `json:"external_id"`
			PlatformID int    `json:"platform_id"`
			Error      string `json:"error"`
		} `json:"book_import_statuses"`
		Mappings []struct {
			State     string `json:"state"`
			BookID    int64  `json:"book_id"`
			EditionID *int64 `json:"edition_id"`
		} `json:"book_mappings"`
	}
	query := `query CheckAudibleImport($entries: [ImportStatusEntryInput!]!, $platform: Int!, $externalID: String!) {
		book_import_statuses(entries: $entries) { status book_id edition_id external_id platform_id error }
		book_mappings(where: {platform_id: {_eq: $platform}, external_id: {_eq: $externalID}}, limit: 2) {
			state book_id edition_id
		}
	}`
	vars := map[string]any{
		"entries":    []map[string]any{{"platform_id": AudiblePlatformID, "external_id": externalID}},
		"platform":   AudiblePlatformID,
		"externalID": externalID,
	}
	if err := c.doCost(ctx, 2, query, vars, &out); err != nil {
		return AudibleImport{}, fmt.Errorf("check audible import %s: %w", asin, err)
	}
	for _, st := range out.Statuses {
		if st.PlatformID != AudiblePlatformID || st.ExternalID != externalID {
			continue
		}
		status := strings.ToLower(strings.TrimSpace(st.Status))
		switch status {
		case "failed", "not_found":
			msg := st.Error
			if msg == "" {
				msg = "Hardcover reported " + status
			}
			return AudibleImport{}, fmt.Errorf("%w: %s", ErrImportFailed, msg)
		case "loaded", "created":
			if st.EditionID != nil && *st.EditionID > 0 {
				return c.verifyImportedEdition(ctx, asin, status, *st.EditionID, bookID)
			}
			// Finished, but the status row has no edition: the Audible
			// link can name it.
			if len(out.Mappings) == 1 && out.Mappings[0].EditionID != nil {
				return c.verifyImportedEdition(ctx, asin, status, *out.Mappings[0].EditionID, bookID)
			}
		case "", "fetching":
		default:
			return AudibleImport{}, fmt.Errorf("%w: Hardcover answered with an unexpected import status %q", ErrImportFailed, st.Status)
		}
		return AudibleImport{Status: status, Pending: true}, nil
	}
	if len(out.Mappings) == 1 && out.Mappings[0].EditionID != nil {
		return c.verifyImportedEdition(ctx, asin, "loaded", *out.Mappings[0].EditionID, bookID)
	}
	return AudibleImport{Status: "fetching", Pending: true}, nil
}

// verifyImportedEdition reads editionID back and checks it is an
// audiobook edition on the requested book, and whether the ASIN's Audible
// link points at it.
func (c *Client) verifyImportedEdition(ctx context.Context, asin, status string, editionID int64, bookID *int64) (AudibleImport, error) {
	var out struct {
		Editions []matchedEditionJSON `json:"editions"`
		Mappings []struct {
			EditionID *int64 `json:"edition_id"`
		} `json:"book_mappings"`
	}
	query := `query VerifyImportedEdition($id: Int!, $platform: Int!, $externalID: String!) {
		editions(where: {id: {_eq: $id}}, limit: 1) { id book_id reading_format_id book { slug } }
		book_mappings(where: {platform_id: {_eq: $platform}, external_id: {_eq: $externalID}}, limit: 2) { edition_id }
	}`
	vars := map[string]any{"id": editionID, "platform": AudiblePlatformID, "externalID": AudibleExternalID(asin)}
	if err := c.doCost(ctx, 2, query, vars, &out); err != nil {
		return AudibleImport{}, fmt.Errorf("verify imported edition %d: %w", editionID, err)
	}
	if len(out.Editions) == 0 {
		// Hardcover can return the id before the edition is readable.
		return AudibleImport{Status: status, Pending: true}, nil
	}
	e := out.Editions[0]
	var reason string
	switch {
	case bookID != nil && e.BookID != *bookID:
		reason = fmt.Sprintf("edition %d is on book %d, not %d", e.ID, e.BookID, *bookID)
	case !e.audiobook():
		reason = fmt.Sprintf("edition %d isn't an audiobook", e.ID)
	}
	if reason != "" {
		// Hardcover can answer with an edition it already had (an ebook or
		// print edition of a book it thinks is the same) while the
		// audiobook sits elsewhere. Look for the audiobook by its ASIN
		// before giving up.
		if found, ok, err := c.FindAudibleEdition(ctx, asin, bookID); err == nil && ok {
			return found, nil
		}
		conflict := &ImportConflict{Reason: reason, BookID: e.BookID, EditionID: e.ID}
		if e.Book != nil {
			conflict.Slug = e.Book.Slug
		}
		return AudibleImport{}, conflict
	}
	res := AudibleImport{Status: status, BookID: e.BookID, EditionID: e.ID}
	if e.Book != nil {
		res.Slug = e.Book.Slug
	}
	for _, m := range out.Mappings {
		if m.EditionID != nil && *m.EditionID == e.ID {
			res.Linked = true
		}
	}
	return res, nil
}

// knownImportStatus reports whether status is one Hardcover's import is
// known to answer with. The import's status values aren't documented; these
// are the ones seen in practice (see audiobookshelf-hardcover-sync).
func knownImportStatus(status string) bool {
	switch status {
	case "", "fetching", "loaded", "created", "failed", "not_found":
		return true
	}
	return false
}

// validASIN reports whether asin looks like an Audible ASIN: ten ASCII
// letters or digits.
func validASIN(asin string) bool {
	if len(asin) != 10 {
		return false
	}
	for _, r := range asin {
		if !(r >= '0' && r <= '9' || r >= 'A' && r <= 'Z') {
			return false
		}
	}
	return true
}

// FindAudibleEdition looks, read-only, for the audiobook edition of the
// Audible asin on Hardcover, on bookID when it is set. Only edition-level
// evidence counts: an audiobook edition whose asin is the ASIN, or an
// Audible link to that edition. A link to the book alone would give the
// book's default audiobook, which may be another recording. ok is false
// when there is none.
func (c *Client) FindAudibleEdition(ctx context.Context, asin string, bookID *int64) (AudibleImport, bool, error) {
	m, found, err := c.FindBookByISBN(ctx, "", asin)
	if err != nil || !found || !m.Audiobook || !m.ASINLinked || m.EditionID == nil {
		return AudibleImport{}, false, err
	}
	if bookID != nil && m.BookID != *bookID {
		return AudibleImport{}, false, nil
	}
	return AudibleImport{Status: "loaded", BookID: m.BookID, EditionID: *m.EditionID, Slug: m.Slug, Linked: m.ASINLinked}, true, nil
}
