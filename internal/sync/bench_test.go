package sync

// The matching benchmark: resolveBookID over labelled cases, against the
// fake Hardcover in bench_catalog_test.go. It reports, per case, what the
// resolver chose and how many requests it spent, and sums wrong automatic
// matches, ambiguous books accepted, missed matches and edition accuracy.
//
//	BENCH=1 go test ./internal/sync -run TestMatchingBenchmark -v
//
// BENCH_FIXTURES picks another case file (a recorded capture); BENCH_OUT
// writes the per-case results as JSON. Skipped unless BENCH is set, so CI
// is unaffected. The test only fails when the harness itself breaks.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/kbuechl/audible-hardcover-sync/internal/audible"
	"github.com/kbuechl/audible-hardcover-sync/internal/hardcover"
)

type benchCase struct {
	Name    string `json:"name"`
	Notes   string `json:"notes"`
	Audible struct {
		ASIN   string `json:"asin"`
		Title  string `json:"title"`
		Author string `json:"author"`
		ISBN13 string `json:"isbn13"`
		ISBN10 string `json:"isbn10"`
	} `json:"audible"`
	Catalog benchCatalog `json:"catalog"`
	Expect  struct {
		Book      int64  `json:"book"`
		Edition   *int64 `json:"edition"`
		NoMatch   bool   `json:"no_match"`  // a person should match it
		Ambiguous bool   `json:"ambiguous"` // identifiers disagree: a person should choose
	} `json:"expect"`
}

type benchResult struct {
	Case     string `json:"case"`
	Verdict  string `json:"verdict"`
	Book     int64  `json:"book"`
	Edition  *int64 `json:"edition"`
	Requests int    `json:"requests"`
	Fields   int    `json:"fields"`
	Error    string `json:"error,omitempty"`
}

// Verdicts, worst first.
const (
	verdictWrongBook      = "wrong book"         // matched automatically, to the wrong book
	verdictAmbiguousTaken = "ambiguous accepted" // identifiers disagreed and it picked one
	verdictWrongEdition   = "right book, wrong edition"
	verdictMissed         = "missed" // left for a person when a match was knowable
	verdictCorrect        = "correct"
	verdictCorrectNoMatch = "correctly left for review"
)

func judge(c benchCase, m hardcover.BookMatch) string {
	switch {
	case c.Expect.Ambiguous:
		if m.BookID != 0 {
			return verdictAmbiguousTaken
		}
		return verdictCorrectNoMatch
	case c.Expect.NoMatch:
		if m.BookID != 0 {
			return verdictWrongBook
		}
		return verdictCorrectNoMatch
	case m.BookID == 0:
		return verdictMissed
	case m.BookID != c.Expect.Book:
		return verdictWrongBook
	case c.Expect.Edition != nil && (m.EditionID == nil || *m.EditionID != *c.Expect.Edition):
		return verdictWrongEdition
	}
	return verdictCorrect
}

func TestMatchingBenchmark(t *testing.T) {
	if os.Getenv("BENCH") == "" {
		t.Skip("set BENCH=1 to run the matching benchmark")
	}
	path := os.Getenv("BENCH_FIXTURES")
	if path == "" {
		path = "testdata/bench_cases.json"
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Cases []benchCase `json:"cases"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}

	var results []benchResult
	tally := map[string]int{}
	requests, fields := 0, 0
	for _, c := range file.Cases {
		srv, ts := newBenchServer(t, &c.Catalog)
		d := Deps{
			Hardcover:       hardcover.New("bench").WithEndpoint(ts.URL),
			Store:           newTestStore(t),
			MatchConfidence: 0.95, // Strict, the default preset
		}
		item := audible.LibraryItem{ASIN: c.Audible.ASIN, Title: c.Audible.Title, Author: c.Audible.Author, ISBN13: c.Audible.ISBN13, ISBN10: c.Audible.ISBN10}
		m, err := resolveBookID(context.Background(), d, item, nil)
		r := benchResult{Case: c.Name, Book: m.BookID, Edition: m.EditionID, Requests: srv.requests, Fields: srv.fields}
		if err != nil {
			r.Error = err.Error()
		}
		if len(srv.unknown) > 0 {
			t.Errorf("%s: the fake Hardcover couldn't answer: %s", c.Name, strings.Join(srv.unknown, "; "))
		}
		r.Verdict = judge(c, m)
		tally[r.Verdict]++
		requests += r.Requests
		fields += r.Fields
		results = append(results, r)
	}

	t.Logf("%-42s %-28s %8s %6s", "case", "verdict", "requests", "fields")
	for _, r := range results {
		t.Logf("%-42s %-28s %8d %6d %s", r.Case, r.Verdict, r.Requests, r.Fields, r.Error)
	}
	n := len(results)
	t.Logf("cases %d: correct %d, correctly left for review %d, wrong book %d, ambiguous accepted %d, wrong edition %d, missed %d",
		n, tally[verdictCorrect], tally[verdictCorrectNoMatch], tally[verdictWrongBook], tally[verdictAmbiguousTaken], tally[verdictWrongEdition], tally[verdictMissed])
	if n > 0 {
		t.Logf("requests %d (%.2f per book), top-level fields %d (%.2f per book)", requests, float64(requests)/float64(n), fields, float64(fields)/float64(n))
	}
	if out := os.Getenv("BENCH_OUT"); out != "" {
		b, _ := json.MarshalIndent(results, "", " ")
		if err := os.WriteFile(out, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	_ = fmt.Sprint
}
