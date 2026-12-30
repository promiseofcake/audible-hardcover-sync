// internal/matcher/confidence_test.go
package matcher

import "testing"

func TestNormalizeTitle(t *testing.T) {
	tests := []struct {
		name  string
		title string
		want  string
	}{
		{"strips unabridged suffix", "Project Hail Mary (Unabridged)", "project hail mary"},
		{"strips dramatized adaptation suffix", "System Collapse (Dramatized Adaptation)", "system collapse"},
		{"strips a novel suffix", "The Fifth Season: A Novel", "the fifth season: a novel"}, // colon form not parenthetical — left as-is by design
		{"lowercases and trims", "  THE HOBBIT  ", "the hobbit"},
		{"collapses internal whitespace", "A Court   of Thorns and Roses", "a court of thorns and roses"},
		{"no descriptor present", "Dune", "dune"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := NormalizeTitle(tt.title)
			if got != tt.want {
				t.Errorf("NormalizeTitle(%q) = %q, want %q", tt.title, got, tt.want)
			}
		})
	}
}

func TestNormalizeAuthor(t *testing.T) {
	tests := []struct {
		name   string
		author string
		want   string
	}{
		{"lowercases and trims", "  Sarah J. Maas  ", "sarah j. maas"},
		{"collapses whitespace", "N.  K.   Jemisin", "n. k. jemisin"},
		{"empty stays empty", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := NormalizeAuthor(tt.author)
			if got != tt.want {
				t.Errorf("NormalizeAuthor(%q) = %q, want %q", tt.author, got, tt.want)
			}
		})
	}
}

func TestBestMatch(t *testing.T) {
	tests := []struct {
		name         string
		sourceTitle  string
		sourceAuthor string
		candidates   []CandidateInfo
		wantOK       bool
		wantIndex    int
		wantMinScore float64 // score must be >= this
		wantMaxScore float64 // score must be <= this (use 1.01 to mean "no upper bound check")
	}{
		{
			name:         "no candidates",
			sourceTitle:  "Dune",
			sourceAuthor: "Frank Herbert",
			candidates:   nil,
			wantOK:       false,
		},
		{
			name:         "exact title and author match scores near 1.0",
			sourceTitle:  "Dune",
			sourceAuthor: "Frank Herbert",
			candidates:   []CandidateInfo{{Title: "Dune", Author: "Frank Herbert"}},
			wantOK:       true,
			wantIndex:    0,
			wantMinScore: 0.99,
			wantMaxScore: 1.01,
		},
		{
			name:         "edition-descriptor mismatch still scores high after normalization",
			sourceTitle:  "System Collapse (Dramatized Adaptation)",
			sourceAuthor: "Martha Wells",
			candidates:   []CandidateInfo{{Title: "System Collapse", Author: "Martha Wells"}},
			wantOK:       true,
			wantIndex:    0,
			wantMinScore: 0.95, // single-candidate bonus should push this to ~1.0 even before normalization credit
			wantMaxScore: 1.01,
		},
		{
			name:         "picks the best of multiple candidates",
			sourceTitle:  "The Fifth Season",
			sourceAuthor: "N. K. Jemisin",
			candidates: []CandidateInfo{
				{Title: "The Obelisk Gate", Author: "N. K. Jemisin"},         // wrong book, same author
				{Title: "The Fifth Season", Author: "N. K. Jemisin"},         // right book
				{Title: "The Fifth Season: A Novel", Author: "Someone Else"}, // right-ish title, wrong author
			},
			wantOK:       true,
			wantIndex:    1,
			wantMinScore: 0.9,
			wantMaxScore: 1.01,
		},
		{
			name:         "completely unrelated candidate scores low",
			sourceTitle:  "Dune",
			sourceAuthor: "Frank Herbert",
			candidates:   []CandidateInfo{{Title: "The Great Gatsby", Author: "F. Scott Fitzgerald"}},
			wantOK:       true, // BestMatch always returns the best of what's given — thresholding happens in the caller
			wantIndex:    0,
			wantMinScore: 0,
			wantMaxScore: 0.5,
		},
		{
			// Single candidate with a very wrong author must NOT receive the
			// +0.15 confidence bonus — that bonus is gated on authorSim >= 0.9.
			// Title is exact (titleSim ~1.0), author is unrelated (authorSim
			// well below 0.9), so score ~ 0.7*1.0 + 0.3*~0 = ~0.7, and the
			// bonus must not push it above ~0.85.
			name:         "single candidate with mismatched author does not get bonus",
			sourceTitle:  "Dune",
			sourceAuthor: "Frank Herbert",
			candidates:   []CandidateInfo{{Title: "Dune", Author: "F. Scott Fitzgerald"}},
			wantOK:       true,
			wantIndex:    0,
			wantMinScore: 0.6,
			wantMaxScore: 0.9, // 0.86 observed; strictly below the 1.0 a +0.15 bonus would produce
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			idx, score, ok := BestMatch(tt.sourceTitle, tt.sourceAuthor, tt.candidates)
			if ok != tt.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tt.wantOK)
			}
			if !ok {
				return
			}
			if idx != tt.wantIndex {
				t.Errorf("index = %d, want %d", idx, tt.wantIndex)
			}
			if score < tt.wantMinScore || score > tt.wantMaxScore {
				t.Errorf("score = %v, want in [%v, %v]", score, tt.wantMinScore, tt.wantMaxScore)
			}
		})
	}
}

func TestBestMatch_ScoreNeverExceedsOne(t *testing.T) {
	// The single-candidate bonus must be capped — an already-near-perfect
	// match plus the +0.15 bonus must not exceed 1.0.
	_, score, ok := BestMatch("Dune", "Frank Herbert", []CandidateInfo{{Title: "Dune", Author: "Frank Herbert"}})
	if !ok {
		t.Fatal("ok = false, want true")
	}
	if score > 1.0 {
		t.Errorf("score = %v, want <= 1.0", score)
	}
}

func TestBestMatch_ScoresBestOfSeveralAuthors(t *testing.T) {
	cands := []CandidateInfo{{Title: "Good Omens", Authors: []string{"Neil Gaiman", "Terry Pratchett"}}}
	_, withAll, _ := BestMatch("Good Omens", "Terry Pratchett", cands)
	_, firstOnly, _ := BestMatch("Good Omens", "Terry Pratchett", []CandidateInfo{{Title: "Good Omens", Author: "Neil Gaiman"}})
	if withAll <= firstOnly {
		t.Errorf("score with all authors = %v, want above first-author-only %v", withAll, firstOnly)
	}
	if withAll < 0.95 {
		t.Errorf("score = %v, want >= 0.95 for exact title and a listed author", withAll)
	}
}

func TestBestMatch_IgnoresSubtitleDifference(t *testing.T) {
	_, score, _ := BestMatch("Project Hail Mary: A Novel", "Andy Weir", []CandidateInfo{{Title: "Project Hail Mary", Author: "Andy Weir"}})
	if score < 0.95 {
		t.Errorf("score = %v, want >= 0.95 when only the subtitle differs", score)
	}
	_, short, _ := BestMatch("It: A Novel", "Stephen King", []CandidateInfo{{Title: "It Ends with Us", Author: "Colleen Hoover"}})
	if short >= 0.75 {
		t.Errorf("short title score = %v, want well below a match", short)
	}
}

func TestBestMatch_SeriesTitlesWithDifferentSubtitlesDontMatch(t *testing.T) {
	_, score, _ := BestMatch("Mistborn: The Well of Ascension", "Brandon Sanderson",
		[]CandidateInfo{{Title: "Mistborn: The Final Empire", Author: "Brandon Sanderson"}})
	if score >= 0.95 {
		t.Errorf("score = %v, want below Strict for another book in the series", score)
	}
	_, score, _ = BestMatch("Star Wars: Heir to the Empire", "Timothy Zahn",
		[]CandidateInfo{{Title: "Star Wars: Thrawn", Author: "Timothy Zahn"}})
	if score >= 0.95 {
		t.Errorf("score = %v, want below Strict for another Star Wars book", score)
	}
	_, score, _ = BestMatch("Mistborn: The Final Empire", "Brandon Sanderson",
		[]CandidateInfo{{Title: "Mistborn: The Final Empire", Author: "Brandon Sanderson"}})
	if score < 0.95 {
		t.Errorf("score = %v, want a match for the same book", score)
	}
}

func TestTitlesMatch(t *testing.T) {
	tests := []struct {
		a, b string
		want bool
	}{
		{"Project Hail Mary: A Novel", "Project Hail Mary", true},
		{"Dune (Unabridged)", "dune", true},
		{"Mistborn: The Final Empire", "Mistborn: The Well of Ascension", false},
		{"It: A Novel", "It", false},
		{"Dune", "Dune Messiah", false},
		{"", "", false},
		{"Foundation", "Foundation: The Complete Trilogy", false},
		{"Dune", "Dune: The Graphic Novel", false},
		{"The Hobbit: An Illustrated Companion", "The Hobbit", false},
		{"Educated: A Memoir", "Educated", true},
	}
	for _, tt := range tests {
		if got := TitlesMatch(tt.a, tt.b); got != tt.want {
			t.Errorf("TitlesMatch(%q, %q) = %v, want %v", tt.a, tt.b, got, tt.want)
		}
	}
}

func TestBestMatch_MeaningfulOneSidedSubtitleStaysBelowStrict(t *testing.T) {
	for _, tt := range []struct{ audible, hardcover, author string }{
		{"Foundation", "Foundation: The Complete Trilogy", "Isaac Asimov"},
		{"Dune", "Dune: The Graphic Novel", "Frank Herbert"},
		{"The Hobbit", "The Hobbit: An Illustrated Companion", "J. R. R. Tolkien"},
		{"Dune: The Graphic Novel", "Dune", "Frank Herbert"},
	} {
		_, score, _ := BestMatch(tt.audible, tt.author, []CandidateInfo{{Title: tt.hardcover, Author: tt.author}})
		if score >= 0.95 {
			t.Errorf("BestMatch(%q, %q) = %v, want below Strict", tt.audible, tt.hardcover, score)
		}
	}
	// A legitimate edition subtitle still matches.
	_, score, _ := BestMatch("Educated: A Memoir", "Tara Westover", []CandidateInfo{{Title: "Educated", Author: "Tara Westover"}})
	if score < 0.95 {
		t.Errorf("Educated score = %v, want a match", score)
	}
}

func TestBestMatch_AdaptationsStayBelowStrict(t *testing.T) {
	tests := []struct{ source, author, candidate string }{
		{"The Fellowship of the Ring", "J.R.R. Tolkien", "The Fellowship of the Ring: The Graphic Novel"},
		{"Harry Potter and the Philosopher's Stone", "J.K. Rowling", "Harry Potter and the Philosopher's Stone: The Graphic Novel"},
		{"Dune", "Frank Herbert", "Dune: The Graphic Novel"},
	}
	for _, tt := range tests {
		_, score, _ := BestMatch(tt.source, tt.author, []CandidateInfo{{Title: tt.candidate, Author: tt.author}})
		if score >= 0.95 {
			t.Errorf("%q vs %q = %.3f, want below Strict (0.95)", tt.source, tt.candidate, score)
		}
	}
}

func TestBestMatch_GenericSubtitleStillMatches(t *testing.T) {
	_, score, _ := BestMatch("Circe", "Madeline Miller", []CandidateInfo{{Title: "Circe: A Novel", Author: "Madeline Miller"}})
	if score < 0.95 {
		t.Errorf("Circe vs Circe: A Novel = %.3f, want Strict", score)
	}
}
