// Package match decides which show and which episode a release belongs to.
package match

import (
	"fmt"
	"strings"

	"github.com/Ebonhawk3829/kishizu/internal/release"
)

// Show is the minimum the matcher needs. The store's Show will satisfy this;
// keeping it as an interface lets the matcher be tested without a database.
type Show interface {
	// CanonicalName is the user's own name for the show.
	CanonicalName() string
	// Aliases are every other title the show is known by, including the
	// schedule's romaji title and any alternate-language names.
	Aliases() []string
	// GroupOffset returns the offset for a release group and whether one is known.
	GroupOffset(group string) (int, bool)
	// KnownOffsets returns every offset this show has exhibited, so an unseen
	// group can be tried against all of them.
	KnownOffsets() []int
	// GroupOffsets returns the offset for every known group. Agreement needs
	// the per-group map: KnownOffsets is deduplicated, so it cannot express
	// "three groups all agree" versus "one group happens to use this offset".
	GroupOffsets() map[string]int
	// GroupSeason returns the season number a group writes for this show,
	// when training has seen one. Groups disagree: Tougen Anki's second arc
	// is S02 to VARYG and S01 to Doomdos, and the schedule calls Jujutsu
	// Kaisen's Culling Game part 2 "Season 4" while every group writes S03.
	GroupSeason(group string) (int, bool)
}

// Result is the outcome of matching one release against one show.
type Result struct {
	Matched bool
	Episode int // local episode number; only meaningful when Matched
	// Confidence is the model's own estimate that this match is right, 0..1.
	// It is built from the evidence available rather than being a constant, so
	// it sharpens as the model learns more about the show.
	Confidence float64
	Reason     string
	// SeasonNote is set by MatchAnySeason when the release's season label
	// disagrees with what is known for the show.
	SeasonNote string
}

// Confident reports whether the model is sure enough to act without asking.
// Asking the user about a confident result wastes their attention, the only
// scarce resource here.
func (r Result) Confident() bool { return r.Confidence >= ConfidentThreshold }

// Threshold is the minimum title score for a release to be eligible at all.
// Measured gap on real data: accepted releases 1.00, best non-match 0.33 — so
// this sits in empty space.
//
// It is a gate, not a score: a release either clears it or it does not, and
// how far it clears it by is discarded. See AliasGate for why.
const Threshold = 0.6

// ConfidentThreshold is the confidence at which the model stops asking.
const ConfidentThreshold = 0.75

// Evidence weights. Hand-tuned, not learned: with a handful of examples per
// show, fitted weights overfit immediately. The structure is fixed but the
// inputs accumulate, so the estimate sharpens with context.
//
// There is no alias weight. The alias is an eligibility gate, not a
// contributor: once a release is eligible, ranking it is the job of the
// release's own properties (group, resolution, codec, source), which the
// preference ranker already does. Folding alias quality into confidence
// inflated confidence for releases that merely looked similar: a short alias
// like "ReZero 4" scored a perfect 1.0 against anything containing those
// tokens.
const (
	wGroupKnown = 0.6 // do we have this exact group's offset
	wAgreement  = 0.4 // do the known offsets agree with each other
)

// LookupOffset finds a group's offset in a per-show offset map.
//
// Exact match first, then a punctuation-normalised comparison, then a
// substring fallback restricted to names of four characters or more.
//
// Substring matching is restricted to names of four characters or more: a
// group named "A" would otherwise match almost anything, and an unrelated
// group silently borrowing another's offset both mis-resolves the episode
// and inflates confidence, since the offset would look known.
//
// One implementation, shared by every Show implementation. Duplicating it in
// an adapter would let the two copies drift — the logic must have one home.
func LookupOffset(group string, offsets map[string]int) (int, bool) {
	if offsets == nil {
		return 0, false
	}
	if group == "" {
		group = "(none)"
	}
	if v, ok := offsets[group]; ok {
		return v, true
	}
	want := release.NormaliseGroup(group)
	if want == "" {
		return 0, false
	}
	for k, v := range offsets {
		if release.NormaliseGroup(k) == want {
			return v, true
		}
	}
	if len(want) >= 4 {
		for k, v := range offsets {
			have := release.NormaliseGroup(k)
			if len(have) >= 4 && (strings.Contains(want, have) || strings.Contains(have, want)) {
				return v, true
			}
		}
	}
	return 0, false
}

// offsetAgreement is how strongly the known offsets concur, 0..1.
//
// It is what makes confidence improve with context: as more groups are learned
// and they agree, an unseen group is a safer guess. When they disagree, an
// unseen group is close to a coin flip and confidence says so.
//
// It counts GROUPS per offset, not distinct offsets. KnownOffsets returns
// distinct values, so three groups agreeing on 0 collapse to a single value and
// would otherwise look exactly as strong as one group on its own.
func offsetAgreement(s Show) float64 {
	groups := s.GroupOffsets()
	if len(groups) == 0 {
		return 0
	}
	counts := map[int]int{}
	for _, off := range groups {
		counts[off]++
	}
	total := len(groups)
	best := 0
	for _, n := range counts {
		if n > best {
			best = n
		}
	}
	return float64(best) / float64(total)
}

// confidence combines the available evidence into a 0..1 estimate.
//
// The alias is not an input: a release that reaches here has already cleared
// the gate. What remains is how much the model trusts the EPISODE NUMBER it
// read, which is a question about groups and offsets, not about titles.
func confidence(groupKnown bool, agreement float64) float64 {
	c := 0.0
	if groupKnown {
		c += wGroupKnown
	}
	c += wAgreement * agreement
	if c > 1 {
		c = 1
	}
	return c
}

// AliasGate reports whether a release title is eligible for a show at all.
//
// It is a gate, not a score. The alias set is wide — the schedule page
// contributes romaji, English, Japanese and synonyms — and those names differ
// widely in how much identity they carry. Scoring them made the short ones
// dangerous: "ReZero 4" is a perfect recall match against any release
// containing those two tokens, so it contributed a full alias score to
// releases that merely looked similar.
//
// Treating the alias as eligibility fixes that. ANY alias that clears the
// threshold makes the release a candidate; how well it cleared is discarded.
// Deciding which candidate to actually download is then left to the criteria
// that genuinely distinguish releases — group, resolution, codec, source —
// which is what the preference ranker already does.
func AliasGate(aliases []string, title string) (bool, string) {
	score := release.TitleScore(aliases, title)
	if score < Threshold {
		return false, fmt.Sprintf("title score %.2f below %.2f", score, Threshold)
	}
	return true, fmt.Sprintf("alias matched (%.2f)", score)
}

// showSeason is the season the show itself claims, 0 when it is
// season-agnostic.
//
// The canonical name wins. When it has no numeric season marker — a roman
// numeral, an English title, "Second Season" in words — the aliases are
// consulted, because the schedule usually supplies a numeric spelling there.
// Contradictory aliases make the show season-agnostic: rejecting on a guess
// between them would drop valid releases.
func showSeason(s Show) int {
	if n := release.SeasonOf(s.CanonicalName()); n != 0 {
		return n
	}
	found := 0
	for _, a := range s.Aliases() {
		n := release.SeasonOf(a)
		if n == 0 {
			continue
		}
		if found == 0 {
			found = n
			continue
		}
		if found != n {
			return 0
		}
	}
	return found
}

// seasonConflict reports whether a release names a different season than the
// show, and no season-agnostic alias brings them together.
//
// A show known by a season-agnostic name — "Re:ZERO Starting Life in Another
// World" rather than "... Season 4" — deliberately spans seasons. If such an
// alias matches, an explicit season is not a contradiction. A show whose every
// name carries a season has no such escape: "Show 3rd Season" must not accept
// "Show S02E03", however many of the other tokens it shares.
func seasonConflict(s Show, title string) (bool, string) {
	got := release.SeasonOf(title)
	// What this group has been seen to call the season wins: it is the
	// group's own convention, confirmed in training.
	group := release.Parse(title).Group
	if group == "" {
		group = "(none)"
	}
	if label, ok := s.GroupSeason(group); ok && label > 0 {
		if got == 0 || got == label {
			return false, ""
		}
		return true, fmt.Sprintf("release is season %d, %s calls this show season %d", got, group, label)
	}
	want := showSeason(s)
	if want == 0 {
		return false, ""
	}
	if got == 0 || got == want {
		return false, ""
	}
	for _, a := range s.Aliases() {
		if release.SeasonOf(a) != 0 {
			continue
		}
		if release.TitleScore([]string{a}, title) >= Threshold {
			return false, ""
		}
	}
	return true, fmt.Sprintf("release is season %d, show is season %d", got, want)
}

// Match decides whether a release belongs to a show, and which episode it is.
//
// The offset is applied PER GROUP, not per show. This is the single most
// important finding from the prototype: within one show, groups disagree about
// numbering. BLEACH TYBW episode 7 is "07" to Erai-raws and "47" to SubsPlease,
// ToonsHub and VARYG. A single show-level offset cannot satisfy both.
func Match(s Show, title string) Result { return matchWith(s, title, true) }

// MatchAnySeason is Match without the season check, for training: a group
// that labels the season differently from the schedule must still be shown,
// so the user can confirm it and teach the group's own label. The result's
// SeasonNote says when the label disagrees.
func MatchAnySeason(s Show, title string) Result { return matchWith(s, title, false) }

func matchWith(s Show, title string, checkSeason bool) Result {
	ok, why := AliasGate(s.Aliases(), title)
	if !ok {
		return Result{Reason: why}
	}

	r := release.Parse(title)

	// A release that names its season must name the show's season. The alias
	// gate is recall, so "Show 3rd Season" and "Show S02E03" share almost every
	// token and clear it comfortably; the season number is the one token that
	// tells them apart. Releases that do not name a season are still allowed,
	// because most titles omit it.
	seasonNote := ""
	if conflict, why := seasonConflict(s, title); conflict {
		// A group whose own label is known and disagrees is a different
		// season, training or not. Only a disagreement with the schedule's
		// numbering is worth showing in training.
		if checkSeason || groupLabelKnown(s, r) {
			return Result{Reason: why}
		}
		seasonNote = why
	}
	res := matchEpisode(s, r)
	res.SeasonNote = seasonNote
	return res
}

// groupLabelKnown reports whether training has seen the season label this
// release's group writes for the show.
func groupLabelKnown(s Show, r release.Release) bool {
	group := r.Group
	if group == "" {
		group = "(none)"
	}
	n, ok := s.GroupSeason(group)
	return ok && n > 0
}

func matchEpisode(s Show, r release.Release) Result {

	raw := r.RawEpisode()
	if raw == 0 {
		// Eligible but the episode number is unreadable. This is the most
		// informative case for training: it needs a human.
		return Result{
			Matched:    true,
			Episode:    0,
			Confidence: 0,
			Reason:     "eligible, episode unreadable",
		}
	}

	group := r.Group
	if group == "" {
		group = "(none)"
	}
	agreement := offsetAgreement(s)

	if off, ok := s.GroupOffset(group); ok {
		ep := raw - off
		if !plausible(ep) {
			return Result{Reason: fmt.Sprintf("episode %d out of range (group %q, offset %d)", ep, group, off)}
		}
		return Result{
			Matched:    true,
			Episode:    ep,
			Confidence: confidence(true, agreement),
			Reason:     fmt.Sprintf("group %q known offset %d", group, off),
		}
	}

	// Unseen group: try every offset this show has exhibited and keep the
	// plausible results. Prefer the smallest, which is the most conservative
	// reading of an ambiguous number.
	best := 0
	for _, off := range s.KnownOffsets() {
		ep := raw - off
		if !plausible(ep) {
			continue
		}
		if best == 0 || ep < best {
			best = ep
		}
	}
	if best == 0 {
		return Result{Reason: fmt.Sprintf("unseen group %q, no plausible offset", group)}
	}
	// No group evidence, so confidence rests entirely on how much the known
	// offsets agree. This is the case that improves with context.
	return Result{
		Matched:    true,
		Episode:    best,
		Confidence: confidence(false, agreement),
		Reason:     fmt.Sprintf("group %q unseen, inferred episode", group),
	}
}

// plausible bounds what counts as a readable episode number.
//
// No upper bound: the season length is unknown for exactly the shows most at
// risk of mis-matching — mid-premiere, run length unannounced — so a bound
// taken from it is absent when needed and present only when unneeded. A wrong
// episode number is caught by the air-date window instead: an episode that
// has not aired yet is not hunted at all.
func plausible(ep int) bool {
	return ep >= 1
}

// MemShow is an in-memory Show, used for tests and for the first slice before
// the store exists.
type MemShow struct {
	Name     string
	Alias    []string
	Offsets  map[string]int
	Defaults []int
	// Seasons is the season label each group writes, when known.
	Seasons map[string]int
}

func (m *MemShow) GroupSeason(group string) (int, bool) {
	return LookupOffset(group, m.Seasons)
}

func (m *MemShow) CanonicalName() string { return m.Name }

func (m *MemShow) Aliases() []string {
	all := append([]string{m.Name}, m.Alias...)
	return all
}

func (m *MemShow) GroupOffset(group string) (int, bool) {
	return LookupOffset(group, m.Offsets)
}

func (m *MemShow) GroupOffsets() map[string]int { return m.Offsets }

func (m *MemShow) KnownOffsets() []int {
	if len(m.Defaults) > 0 {
		return m.Defaults
	}
	seen := map[int]bool{}
	var out []int
	for _, v := range m.Offsets {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	if len(out) == 0 {
		return []int{0}
	}
	return out
}
