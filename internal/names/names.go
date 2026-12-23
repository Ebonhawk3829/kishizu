// Package names turns the names a show arrives with into the names kishizu
// can use: for matching a release title, and for searching the indexer.
//
// Names arrive dirty. The schedule's page title carries a site suffix
// (": Release Date, Premiere Countdown & Streams") and a combined
// "Romaji (English)" form that no release is ever titled with. And a clean
// name can still be the wrong thing to search for: Nyaa requires every word
// of a query to be in the title, so "Kantei Skill de Nariagaru 3rd Season"
// misses every group that writes "S03E12" instead of "3rd Season".
package names

import (
	"regexp"
	"strings"
)

// siteSuffix is what the schedule's page title appends to the show's name. It
// differs by status:
//
//	upcoming  ": Release Date, Premiere Countdown & Streams"
//	airing    ": Episode 12 Release Date & Countdown"
//	finished  ": Episodes, Streams & Where to Watch"
var siteSuffix = regexp.MustCompile(`(?i)\s*:\s*((episode \d+ )?release date|episodes, streams).*$`)

// Clean returns the usable names inside one raw name: the site suffix
// removed, and a "Romaji (English)" pair split into its two halves. A name
// that needs no cleaning comes back as itself.
func Clean(raw string) []string {
	s := strings.TrimSpace(siteSuffix.ReplaceAllString(raw, ""))
	if s == "" {
		return nil
	}
	// "Romaji (English)": a trailing parenthetical of several words is a
	// second name, not part of the first. A short one, "(2026)" or "(TV)",
	// is left alone.
	if strings.HasSuffix(s, ")") {
		if i := matchingOpen(s); i > 0 {
			inner := strings.TrimSpace(s[i+1 : len(s)-1])
			outer := strings.TrimSpace(s[:i])
			if len(strings.Fields(inner)) >= 3 && outer != "" {
				return []string{outer, inner}
			}
		}
	}
	return []string{s}
}

// matchingOpen finds the "(" that pairs with the final ")".
func matchingOpen(s string) int {
	depth := 0
	for i := len(s) - 1; i >= 0; i-- {
		switch s[i] {
		case ')':
			depth++
		case '(':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

// CleanAll cleans every name and drops duplicates, keeping first-seen order.
func CleanAll(raw []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, r := range raw {
		for _, n := range Clean(r) {
			k := strings.ToLower(n)
			if !seen[k] {
				seen[k] = true
				out = append(out, n)
			}
		}
	}
	return out
}

// seasonWords are the ways a title says which season or part it is.
var seasonWords = regexp.MustCompile(`(?i)\b((\d+(st|nd|rd|th)|` + ordinals + `)\s+(season|part|cour)|(season|part|cour)\s*(\d+|` + numberWords + `)|s\d{1,2})\b`)

const (
	ordinals    = `first|second|third|fourth|fifth|sixth|seventh|eighth|ninth|tenth|final`
	numberWords = `one|two|three|four|five|six|seven|eight|nine|ten`
)

// romanTail is a trailing sequel numeral: "Mushoku Tensei III". Uppercase
// only, so an ordinary word is never mistaken for one.
var romanTail = regexp.MustCompile(`\s+(II|III|IV|V|VI|VII|VIII|IX|X)$`)

// StripSeason removes the season and part from a name: what is left is the
// show's own name, as groups that write "S03E12" title it.
func StripSeason(name string) string {
	s := seasonWords.ReplaceAllString(name, " ")
	s = tidy(s)
	s = romanTail.ReplaceAllString(s, "")
	return tidy(s)
}

// tidy collapses spaces, drops words that are only punctuation (left behind
// when a season is cut from the middle of a name), and trims dangling
// separators.
func tidy(s string) string {
	var out []string
	for _, w := range strings.Fields(s) {
		if strings.Trim(w, ":-–,.") == "" {
			continue
		}
		out = append(out, w)
	}
	return strings.Trim(strings.Join(out, " "), " :-–,")
}

// mainTitle is the part of a name before its subtitle: "Tougen Anki" from
// "Tougen Anki: Nikko Kegon no Taki-hen". Empty when there is no subtitle,
// or when what is left is too short to identify anything.
func mainTitle(name string) string {
	i := strings.Index(name, ": ")
	if i < 0 {
		return ""
	}
	m := tidy(name[:i])
	if len(strings.ReplaceAll(m, " ", "")) < 6 {
		return ""
	}
	return m
}

// MaxSearches caps how many queries one show sends per poll.
const MaxSearches = 8

// Searches returns the indexer queries for a show, broadest first.
//
// For each name: the name itself, the name without its season, and the
// title before its subtitle (with and without season). Broad queries find
// groups however they write the rest of the title; the full names are kept
// because a broad query is capped at 75 results and can push older
// episodes out.
func Searches(raw []string) []string {
	var cands []string
	for _, n := range CleanAll(raw) {
		cands = append(cands, n, StripSeason(n))
		if m := mainTitle(n); m != "" {
			cands = append(cands, m, StripSeason(m))
		}
	}
	var out []string
	seen := map[string]bool{}
	for _, c := range cands {
		q := ForIndexer(c)
		k := strings.ToLower(q)
		if len(strings.ReplaceAll(q, " ", "")) < 4 || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, q)
	}
	// Broadest first: fewer words, fewer ways to miss.
	sortByWords(out)
	if len(out) > MaxSearches {
		out = out[:MaxSearches]
	}
	return out
}

func sortByWords(qs []string) {
	n := func(s string) int { return len(strings.Fields(s)) }
	for i := 1; i < len(qs); i++ {
		for j := i; j > 0 && (n(qs[j]) < n(qs[j-1]) || (n(qs[j]) == n(qs[j-1]) && len(qs[j]) < len(qs[j-1]))); j-- {
			qs[j], qs[j-1] = qs[j-1], qs[j]
		}
	}
}

// ForIndexer rewrites a name so the indexer reads it as plain words.
//
// Nyaa's search has operators: a word starting with "-" is excluded, "|" is
// OR, quotes make a phrase and brackets group. Names contain all of these by
// accident: "Re:ZERO -Starting Life in Another World-" asks for releases
// WITHOUT "Starting", and finds nothing.
func ForIndexer(name string) string {
	r := strings.NewReplacer(`"`, " ", "|", " ", "(", " ", ")", " ", "“", " ", "”", " ")
	words := strings.Fields(r.Replace(name))
	out := words[:0]
	for _, w := range words {
		w = strings.Trim(w, "-–")
		if w != "" {
			out = append(out, w)
		}
	}
	return strings.Join(out, " ")
}
