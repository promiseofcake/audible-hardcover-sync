package hardcover

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func fastImportPolling(t *testing.T) {
	t.Helper()
	wait, poll := importWait, importPoll
	importWait, importPoll = time.Second, time.Millisecond
	t.Cleanup(func() { importWait, importPoll = wait, poll })
}

func TestImportAudible_AnchoredCreatesVerifiedEdition(t *testing.T) {
	var mutations int
	_, c := newTestServer(t, func(query string, vars map[string]any) (any, error) {
		switch {
		case strings.Contains(query, "upsert_book"):
			mutations++
			book := vars["book"].(map[string]any)
			if book["external_id"] != "B08GB58KD5:us" || book["platform_id"] != float64(AudiblePlatformID) || book["book_id"] != float64(10) {
				t.Errorf("upsert_book book = %v, want the US Audible id anchored to book 10", book)
			}
			return map[string]any{"upsert_book": map[string]any{
				"status": "created", "book": map[string]any{"id": 10}, "edition_id": 55,
			}}, nil
		case strings.Contains(query, "VerifyImportedEdition"):
			if vars["externalID"] != "B08GB58KD5:us" {
				t.Errorf("verify externalID = %v", vars["externalID"])
			}
			return map[string]any{
				"editions": []map[string]any{{
					"id": 55, "book_id": 10, "reading_format_id": 2, "book": map[string]any{"slug": "dune"},
				}},
				"book_mappings": []map[string]any{{"edition_id": 55}},
			}, nil
		}
		t.Fatalf("unexpected query %s", query)
		return nil, nil
	})
	book := int64(10)
	res, err := c.ImportAudible(context.Background(), " b08gb58kd5 ", &book)
	if err != nil {
		t.Fatalf("ImportAudible() error = %v", err)
	}
	if res.Pending || res.BookID != 10 || res.EditionID != 55 || res.Slug != "dune" || !res.Linked {
		t.Errorf("ImportAudible() = %+v, want book 10 edition 55, linked", res)
	}
	if mutations != 1 {
		t.Errorf("mutations = %d, want 1", mutations)
	}
}

func TestImportAudible_WaitsForFetchingImport(t *testing.T) {
	fastImportPolling(t)
	checks := 0
	_, c := newTestServer(t, func(query string, vars map[string]any) (any, error) {
		switch {
		case strings.Contains(query, "upsert_book"):
			return map[string]any{"upsert_book": map[string]any{"status": "fetching"}}, nil
		case strings.Contains(query, "CheckAudibleImport"):
			checks++
			status := map[string]any{"status": "fetching", "external_id": "B08GB58KD5:us", "platform_id": AudiblePlatformID}
			if checks > 1 {
				status = map[string]any{"status": "loaded", "book_id": 10, "edition_id": 55, "external_id": "B08GB58KD5:us", "platform_id": AudiblePlatformID}
			}
			return map[string]any{"book_import_statuses": []any{status}, "book_mappings": []any{}}, nil
		case strings.Contains(query, "VerifyImportedEdition"):
			return map[string]any{"editions": []map[string]any{{"id": 55, "book_id": 10, "reading_format_id": 2}}}, nil
		}
		return nil, errors.New("unexpected query")
	})
	res, err := c.ImportAudible(context.Background(), "B08GB58KD5", nil)
	if err != nil {
		t.Fatalf("ImportAudible() error = %v", err)
	}
	if res.Pending || res.EditionID != 55 || res.BookID != 10 || res.Linked {
		t.Errorf("ImportAudible() = %+v, want unlinked edition 55 after waiting", res)
	}
}

func TestImportAudible_StillPendingAfterWait(t *testing.T) {
	fastImportPolling(t)
	_, c := newTestServer(t, func(query string, vars map[string]any) (any, error) {
		if strings.Contains(query, "upsert_book") {
			return map[string]any{"upsert_book": map[string]any{"status": "fetching"}}, nil
		}
		return map[string]any{"book_import_statuses": []any{}, "book_mappings": []any{}}, nil
	})
	res, err := c.ImportAudible(context.Background(), "B08GB58KD5", nil)
	if err != nil || !res.Pending {
		t.Fatalf("ImportAudible() = %+v, %v, want pending", res, err)
	}
}

func TestImportAudible_NonAudiobookEditionIsConflict(t *testing.T) {
	_, c := newTestServer(t, func(query string, vars map[string]any) (any, error) {
		if strings.Contains(query, "upsert_book") {
			return map[string]any{"upsert_book": map[string]any{"status": "loaded", "edition_id": 7}}, nil
		}
		return map[string]any{"editions": []map[string]any{{"id": 7, "book_id": 10, "reading_format_id": 1}}}, nil
	})
	book := int64(10)
	if _, err := c.ImportAudible(context.Background(), "B08GB58KD5", &book); !errors.Is(err, ErrImportConflict) {
		t.Fatalf("ImportAudible() error = %v, want ErrImportConflict", err)
	}
}

func TestImportAudible_OtherBookIsConflict(t *testing.T) {
	_, c := newTestServer(t, func(query string, vars map[string]any) (any, error) {
		return map[string]any{"upsert_book": map[string]any{"status": "loaded", "book": map[string]any{"id": 99}, "edition_id": 7}}, nil
	})
	book := int64(10)
	if _, err := c.ImportAudible(context.Background(), "B08GB58KD5", &book); !errors.Is(err, ErrImportConflict) {
		t.Fatalf("ImportAudible() error = %v, want ErrImportConflict", err)
	}
}

func TestImportAudible_ErrorsAreFailures(t *testing.T) {
	_, c := newTestServer(t, func(query string, vars map[string]any) (any, error) {
		return map[string]any{"upsert_book": map[string]any{"errors": []string{"Not found on Audible"}}}, nil
	})
	if _, err := c.ImportAudible(context.Background(), "B08GB58KD5", nil); !errors.Is(err, ErrImportFailed) {
		t.Fatalf("ImportAudible() error = %v, want ErrImportFailed", err)
	}
}

func TestImportAudible_RejectsBadASINWithoutRequest(t *testing.T) {
	_, c := newTestServer(t, func(query string, vars map[string]any) (any, error) {
		t.Fatalf("no request expected, got %s", query)
		return nil, nil
	})
	for _, asin := range []string{"", "B08GB58KD", "B08GB58KD5X", "B08GB58K/5"} {
		if _, err := c.ImportAudible(context.Background(), asin, nil); !errors.Is(err, ErrImportFailed) {
			t.Errorf("ImportAudible(%q) error = %v, want ErrImportFailed", asin, err)
		}
	}
}

func TestImportAudible_MissingScope(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte(`{"error":"insufficient_scope","error_description":"Missing scopes: write:catalog:append","scope":"write:catalog:append"}`))
	}))
	t.Cleanup(srv.Close)
	c := New("test-token")
	c.endpoint = srv.URL
	c.httpClient = srv.Client()
	c.limiter = newLimiter(0)

	_, err := c.ImportAudible(context.Background(), "B08GB58KD5", nil)
	if !errors.Is(err, ErrInsufficientScope) || !strings.Contains(err.Error(), "write:catalog:append") {
		t.Fatalf("ImportAudible() error = %v, want ErrInsufficientScope naming write:catalog:append", err)
	}
}

func checkServer(t *testing.T, status map[string]any, mappings []any) *Client {
	t.Helper()
	_, c := newTestServer(t, func(query string, vars map[string]any) (any, error) {
		if strings.Contains(query, "VerifyImportedEdition") {
			return map[string]any{"editions": []map[string]any{{"id": 55, "book_id": 10, "reading_format_id": 2}}}, nil
		}
		statuses := []any{}
		if status != nil {
			status["external_id"] = "B08GB58KD5:us"
			status["platform_id"] = AudiblePlatformID
			statuses = append(statuses, status)
		}
		return map[string]any{"book_import_statuses": statuses, "book_mappings": mappings}, nil
	})
	return c
}

func TestCheckAudibleImport_Statuses(t *testing.T) {
	ctx := context.Background()
	// Finished without an edition id, but the Audible link names it.
	c := checkServer(t, map[string]any{"status": "loaded", "book_id": 10}, []any{map[string]any{"state": "loaded", "book_id": 10, "edition_id": 55}})
	if res, err := c.CheckAudibleImport(ctx, "B08GB58KD5", nil); err != nil || res.Pending || res.EditionID != 55 {
		t.Errorf("loaded without edition id = %+v, %v; want edition 55 from the link", res, err)
	}
	// An unknown status is an error, not pending forever.
	c = checkServer(t, map[string]any{"status": "exploded"}, []any{})
	if _, err := c.CheckAudibleImport(ctx, "B08GB58KD5", nil); !errors.Is(err, ErrImportFailed) {
		t.Errorf("unknown status error = %v, want ErrImportFailed", err)
	}
	// A terminal failure names Hardcover's reason.
	c = checkServer(t, map[string]any{"status": "not_found", "error": "No such ASIN"}, []any{})
	if _, err := c.CheckAudibleImport(ctx, "B08GB58KD5", nil); !errors.Is(err, ErrImportFailed) || !strings.Contains(err.Error(), "No such ASIN") {
		t.Errorf("not_found error = %v", err)
	}
	// Fetching stays pending.
	c = checkServer(t, map[string]any{"status": "fetching"}, []any{})
	if res, err := c.CheckAudibleImport(ctx, "B08GB58KD5", nil); err != nil || !res.Pending {
		t.Errorf("fetching = %+v, %v; want pending", res, err)
	}
}

func TestImportAudible_UnexpectedStatusIsAnError(t *testing.T) {
	_, c := newTestServer(t, func(query string, vars map[string]any) (any, error) {
		return map[string]any{"upsert_book": map[string]any{"status": "weird"}}, nil
	})
	if _, err := c.ImportAudible(context.Background(), "B08GB58KD5", nil); !errors.Is(err, ErrImportFailed) {
		t.Fatalf("ImportAudible() error = %v, want ErrImportFailed", err)
	}
}

func TestImportAudible_NonAudiobookEditionFindsAudiobookByASIN(t *testing.T) {
	// Hardcover answers with the Kindle edition of a book it thinks is the
	// same, but the ASIN's audiobook edition exists: use that.
	_, c := newTestServer(t, func(query string, vars map[string]any) (any, error) {
		switch {
		case strings.Contains(query, "upsert_book"):
			return map[string]any{"upsert_book": map[string]any{"status": "loaded", "edition_id": 7}}, nil
		case strings.Contains(query, "VerifyImportedEdition"):
			return map[string]any{"editions": []map[string]any{{"id": 7, "book_id": 10, "reading_format_id": 4}}}, nil
		}
		return map[string]any{
			"editions":      []map[string]any{{"id": 8, "book_id": 12, "asin": "B0106GNI6K", "reading_format_id": 2, "book": map[string]any{"slug": "nazi-hunter-atlantis"}}},
			"book_mappings": []map[string]any{},
		}, nil
	})
	got, err := c.ImportAudible(context.Background(), "B0106GNI6K", nil)
	if err != nil {
		t.Fatalf("ImportAudible() error = %v", err)
	}
	if got.BookID != 12 || got.EditionID != 8 || got.Slug != "nazi-hunter-atlantis" {
		t.Errorf("ImportAudible() = %+v, want the audiobook edition 8 on book 12", got)
	}
}

func TestImportAudible_ConflictSaysWhereItLanded(t *testing.T) {
	_, c := newTestServer(t, func(query string, vars map[string]any) (any, error) {
		switch {
		case strings.Contains(query, "upsert_book"):
			return map[string]any{"upsert_book": map[string]any{"status": "loaded", "edition_id": 30497449}}, nil
		case strings.Contains(query, "VerifyImportedEdition"):
			return map[string]any{"editions": []map[string]any{{"id": 30497449, "book_id": 55, "reading_format_id": 4, "book": map[string]any{"slug": "i-am-cowboy"}}}}, nil
		}
		return map[string]any{"editions": []map[string]any{}, "book_mappings": []map[string]any{}}, nil
	})
	_, err := c.ImportAudible(context.Background(), "B0106GNI6K", nil)
	var conflict *ImportConflict
	if !errors.As(err, &conflict) || !errors.Is(err, ErrImportConflict) {
		t.Fatalf("ImportAudible() error = %v, want an ImportConflict", err)
	}
	if conflict.BookID != 55 || conflict.Slug != "i-am-cowboy" || conflict.EditionID != 30497449 {
		t.Errorf("conflict = %+v", conflict)
	}
}

func TestImportAudible_BookLevelLinkDoesNotEstablishSuccess(t *testing.T) {
	// The import answers with an ebook edition; Hardcover links the ASIN
	// only to the book, whose default audiobook is another recording.
	// That's no evidence of this audiobook, so it stays a conflict.
	_, c := newTestServer(t, func(query string, vars map[string]any) (any, error) {
		switch {
		case strings.Contains(query, "upsert_book"):
			return map[string]any{"upsert_book": map[string]any{"status": "loaded", "edition_id": 7}}, nil
		case strings.Contains(query, "VerifyImportedEdition"):
			return map[string]any{"editions": []map[string]any{{"id": 7, "book_id": 10, "reading_format_id": 4}}}, nil
		}
		return map[string]any{
			"editions":      []map[string]any{},
			"book_mappings": []map[string]any{{"book_id": 10, "book": map[string]any{"slug": "x", "default_audio_edition_id": 777}}},
		}, nil
	})
	if _, err := c.ImportAudible(context.Background(), "B0106GNI6K", nil); !errors.Is(err, ErrImportConflict) {
		t.Fatalf("ImportAudible() error = %v, want ErrImportConflict", err)
	}
}
