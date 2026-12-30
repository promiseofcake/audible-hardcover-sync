// internal/matcher/confidence.go
package matcher

import (
	"regexp"
	"strings"

	"github.com/adrg/strutil"
	"github.com/adrg/strutil/metrics"
)

// editionDescriptorRe matches common audiobook edition-descriptor
// parentheticals so they don't count against a title's fuzzy-match score —
// e.g. "System Collapse (Dramatized Adaptation)" should compare cleanly
// against Hardcover's plain "System Collapse".
var editionDescriptorRe = regexp.MustCompile(`(?i)\s*[\(\[][^)\]]*\b(unabridged|abridged|dramatized|adaptation|a novel|audiobook)\b[^)\]]*[\)\]]\s*`)

// NormalizeTitle lowercases, strips common audiobook edition-descriptor
// parentheticals, and collapses whitespace, for fuzzy title comparison.
func NormalizeTitle(title string) string {
	t := editionDescriptorRe.ReplaceAllString(title, " ")
	t = strings.ToLower(t)
	t = strings.Join(strings.Fields(t), " ")
	t = strings.Trim(t, " .,:;-")
	return t
}

// NormalizeAuthor lowercases and collapses whitespace for fuzzy author
// comparison. Deliberately lighter-touch than NormalizeTitle — author
// names don't carry edition-descriptor noise.
func NormalizeAuthor(author string) string {
	a := strings.ToLower(author)
	a = strings.Join(strings.Fields(a), " ")
	return strings.TrimSpace(a)
}

// CandidateInfo is the minimal identifying data BestMatch needs for one
// Hardcover search result.
type CandidateInfo struct {
	Title  string
	Author string
	// Authors, when set, lists every author Hardcover has for the book.
	// The best-matching one is scored, so a book whose first listed
	// contributor is a co-author, translator or illustrator still matches.
	Authors []string
}

var jaroWinkler = metrics.NewJaroWinkler()

// mainTitle drops a subtitle after a colon: "Dune: Deluxe Edition" →
// "dune". Audible and Hardcover often disagree on whether the subtitle is
// part of the title.
func mainTitle(normalized string) string {
	if i := strings.Index(normalized, ":"); i > 0 {
		return strings.TrimSpace(normalized[:i])
	}
	return normalized
}

func titleSimilarity(a, b string) float64 {
	na, nb := NormalizeTitle(a), NormalizeTitle(b)
	if sa, sb, ok := sameSeriesSubtitles(na, nb); ok {
		// "Star Wars: Thrawn" against "Star Wars: Heir to the Empire": the
		// shared series prefix says nothing, and Jaro-Winkler rewards a
		// shared prefix, so only the subtitles are compared.
		return strutil.Similarity(sa, sb, jaroWinkler)
	}
	best := strutil.Similarity(na, nb, jaroWinkler)
	if ma, mb, ok := subtitleOnOneSide(na, nb); ok {
		if s := strutil.Similarity(ma, mb, jaroWinkler); s > best {
			best = s
		}
		// "Dune" against "Dune: The Graphic Novel" or "Foundation: The
		// Complete Trilogy" is often another book. The weight applies to
		// the final score, not only the main-title comparison: a long
		// shared prefix alone scores over 0.9 against the full title.
		switch sub := oneSidedSubtitle(na, nb); {
		case adaptationSubtitle(sub):
			best *= adaptationWeight
		case !genericSubtitle(sub):
			best *= oneSidedSubtitleWeight
		}
	}
	return best
}

// adaptationWeight scales a match against a title whose one-sided
// subtitle names an adaptation: a graphic novel or a screenplay is another
// work by the same author, so it ranks well below the book itself.
const adaptationWeight = 0.6

// adaptationWords mark a subtitle as naming an adaptation.
var adaptationWords = []string{"graphic novel", "manga", "comic", "screenplay", "movie tie", "film tie", "picture book", "coloring book", "colouring book"}

func adaptationSubtitle(subtitle string) bool {
	for _, w := range adaptationWords {
		if strings.Contains(subtitle, w) {
			return true
		}
	}
	return false
}

// oneSidedSubtitleWeight scales a main-title match when the other title's
// subtitle says something: high enough to rank the book, too low to pass
// Strict or earn the single-result bonus on its own.
const oneSidedSubtitleWeight = 0.85

// genericSubtitles say nothing about which book it is.
var genericSubtitles = map[string]bool{
	"a novel": true, "the novel": true, "novel": true, "a novella": true,
	"a memoir": true, "a thriller": true, "a mystery": true, "a romance": true,
	"a love story": true, "stories": true, "a true story": true,
}

func genericSubtitle(subtitle string) bool {
	return genericSubtitles[strings.TrimSpace(subtitle)]
}

// oneSidedSubtitle returns the subtitle of whichever normalized title has
// one.
func oneSidedSubtitle(na, nb string) string {
	for _, t := range []string{na, nb} {
		if m := mainTitle(t); m != t {
			return strings.TrimSpace(t[len(m)+1:])
		}
	}
	return ""
}

// subtitleOnOneSide returns the titles to compare without a subtitle, and
// true, only when exactly one of the normalized titles has a subtitle:
// "project hail mary: a novel" against "project hail mary". Two titles
// with different subtitles are different books in a series, like
// "mistborn: the final empire" and "mistborn: the well of ascension", so
// they are never compared on their main titles. The main titles need a
// few letters, so "it: a novel" can't match "it ends".
func subtitleOnOneSide(na, nb string) (string, string, bool) {
	ma, mb := mainTitle(na), mainTitle(nb)
	if (ma != na) == (mb != nb) || len(ma) < 4 || len(mb) < 4 {
		return "", "", false
	}
	return ma, mb, true
}

// sameSeriesSubtitles returns both subtitles, and true, when both titles
// have a subtitle after the same main title.
func sameSeriesSubtitles(na, nb string) (string, string, bool) {
	ma, mb := mainTitle(na), mainTitle(nb)
	if ma == na || mb == nb || ma != mb {
		return "", "", false
	}
	return dropArticle(na[len(ma)+1:]), dropArticle(nb[len(mb)+1:]), true
}

// dropArticle trims a leading "the", "a" or "an", which would otherwise
// count as a shared prefix.
func dropArticle(s string) string {
	s = strings.TrimSpace(s)
	for _, a := range []string{"the ", "a ", "an "} {
		if strings.HasPrefix(s, a) {
			return strings.TrimSpace(s[len(a):])
		}
	}
	return s
}

// TitlesMatch reports whether a and b are the same book's title, for
// choices stricter than a ranking, like which Hardcover book to add an
// audiobook edition to: equal once normalized, or differing only by a
// subtitle that says nothing, like "A Novel". "Dune" and "Dune: The
// Graphic Novel" don't match.
func TitlesMatch(a, b string) bool {
	na, nb := NormalizeTitle(a), NormalizeTitle(b)
	if na == nb {
		return na != ""
	}
	ma, mb, ok := subtitleOnOneSide(na, nb)
	return ok && ma == mb && genericSubtitle(oneSidedSubtitle(na, nb))
}

func titleAuthorScore(sourceTitle, sourceAuthor string, c CandidateInfo) (score, authorSim, titleSim float64) {
	titleSim = titleSimilarity(sourceTitle, c.Title)
	authors := c.Authors
	if len(authors) == 0 {
		authors = []string{c.Author}
	}
	for _, a := range authors {
		if s := strutil.Similarity(NormalizeAuthor(sourceAuthor), NormalizeAuthor(a), jaroWinkler); s > authorSim {
			authorSim = s
		}
	}
	score = 0.7*titleSim + 0.3*authorSim
	return score, authorSim, titleSim
}

// BestMatch scores every candidate against the source title/author and
// returns the index and score of the best one. If there is exactly one
// candidate and its author and title similarities are >= 0.9, a +0.15 confidence bonus
// is applied (capped at 1.0) — Hardcover's own search already did real
// fuzzy title matching to produce that one result, so being the sole hit
// with a confident author match is independent evidence beyond raw title
// string distance. Returns ok=false only when candidates is empty; the
// caller is responsible for comparing the returned score against its own
// threshold — BestMatch always returns the best of what it's given.
func BestMatch(sourceTitle, sourceAuthor string, candidates []CandidateInfo) (index int, score float64, ok bool) {
	if len(candidates) == 0 {
		return 0, 0, false
	}

	bestIdx := 0
	bestScore := -1.0
	var bestAuthorSim, bestTitleSim float64
	for i, c := range candidates {
		s, authorSim, titleSim := titleAuthorScore(sourceTitle, sourceAuthor, c)
		if s > bestScore {
			bestIdx = i
			bestScore = s
			bestAuthorSim = authorSim
			bestTitleSim = titleSim
		}
	}

	// The bonus needs a close title too: Jaro-Winkler favours a shared
	// prefix, so "Dune" scores about 0.87 against "Dune Messiah", which the
	// bonus alone would lift past Strict.
	if len(candidates) == 1 && bestAuthorSim >= 0.9 && bestTitleSim >= 0.9 {
		bestScore += 0.15
		if bestScore > 1.0 {
			bestScore = 1.0
		}
	}

	return bestIdx, bestScore, true
}
