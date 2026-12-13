// Package train implements the training loop.
//
// The tool searches Nyaa using the show's aliases and offers the results for
// grading, most informative first. Each grade refits the model: episode offsets
// per release group, hard filters, and soft preferences.
//
// Candidates are ordered by NOVELTY — how much of a title the model has not
// seen before — not by the model's own uncertainty. Novelty is a measurable
// property of the data; uncertainty would ask the model to rate itself. Every
// grade therefore teaches something new, and an empty list means there is
// genuinely nothing left to learn.
//
// Nothing is filtered out for looking confidently resolved. A confidently
// wrong model is the worst failure mode, and hiding those is how it goes
// unnoticed.
package train

import (
	"fmt"
	"github.com/Ebonhawk3829/kishizu/internal/names"
	"sort"
	"strconv"
	"strings"

	"github.com/Ebonhawk3829/kishizu/internal/match"
	"github.com/Ebonhawk3829/kishizu/internal/nyaa"
	"github.com/Ebonhawk3829/kishizu/internal/release"
	"github.com/Ebonhawk3829/kishizu/internal/store"
)

// Candidate is a release the tool is asking about.
type Candidate struct {
	Item        nyaa.Item
	Episode     int // 0 when unreadable — the most informative case
	Uncertainty float64
	Why         string
	// Novelty is how much of this title the model has NOT seen before, 0..1.
	// Used to order the list so every grade teaches something new.
	Novelty float64
	// Unseen lists what is new about it, for display.
	Unseen []string
	// SeasonNote says when the release's season label differs from what is
	// known for the show. Accepting it teaches the group's own label.
	SeasonNote string
}

// Session is one training run for one show.
type Session struct {
	// AnySeason shows releases whose season label disagrees with the
	// schedule's. Set when the candidates are already limited to this
	// season's dates.
	AnySeason bool
	st        *store.Store
	show      *store.Show
	m         *match.MemShow // working model, refit as answers arrive

	TargetEp int
	Asked    map[string]bool
	Accepted int
	Rejected int
	// gradedTokens remembers quality tokens already confirmed this session,
	// so novelty stops re-offering a title for a token the user has seen.
	gradedTokens map[string]bool
}

// NewSession starts training for a show at a given episode.
func NewSession(st *store.Store, sh *store.Show, targetEp int) (*Session, error) {
	offsets, err := st.GroupOffsets(sh.ID)
	if err != nil {
		return nil, err
	}
	known := distinct(offsets)
	seasons, err := st.GroupSeasons(sh.ID)
	if err != nil {
		return nil, err
	}

	return &Session{
		st:           st,
		show:         sh,
		m:            &match.MemShow{Name: sh.CanonicalName, Alias: names.CleanAll(sh.Aliases), Offsets: offsets, Defaults: known, Seasons: seasons},
		TargetEp:     targetEp,
		Asked:        map[string]bool{},
		gradedTokens: map[string]bool{},
	}, nil
}

// Seed records the initial example and derives the first offset from it.
func (s *Session) Seed(title string) error {
	r := release.Parse(title)
	raw := r.RawEpisode()
	if raw == 0 {
		return fmt.Errorf("cannot read an episode number from %q", title)
	}
	group := r.Group
	if group == "" {
		group = "(none)"
	}
	off := raw - s.TargetEp

	s.m.Offsets[group] = off
	s.learnSeason(group, r)
	s.m.Defaults = distinct(s.m.Offsets)
	s.Accepted++
	return nil
}

// Teach records a known-good example supplied by the user: this release title
// is this episode. It is the same learning step as Seed, but available at any
// point in the session rather than only at the start.
//
// The user often knows a correct release that the feed ranking buried, or wants
// to correct a wrong offset directly instead of answering questions until the
// model happens to converge.
func (s *Session) Teach(title string, ep int) error {
	r := release.Parse(title)
	raw := r.RawEpisode()
	if raw == 0 {
		return fmt.Errorf("cannot read an episode number from %q", title)
	}
	if ep < 1 {
		return fmt.Errorf("episode must be >= 1, got %d", ep)
	}
	group := r.Group
	if group == "" {
		group = "(none)"
	}
	s.m.Offsets[group] = raw - ep
	s.learnSeason(group, r)
	s.m.Defaults = distinct(s.m.Offsets)
	s.Accepted++
	return nil
}

// learnSeason records the season a confirmed release's group writes, when
// the title carries one: that group's label is then what its releases are
// checked against, not the schedule's numbering.
func (s *Session) learnSeason(group string, r release.Release) {
	n := r.SeasonNumber()
	if n <= 0 {
		return
	}
	if s.m.Seasons == nil {
		s.m.Seasons = map[string]int{}
	}
	s.m.Seasons[group] = n
}

// noveltyWeights say how much a newly-seen value is worth learning.
//
// Weighted by consequence, not by count. An unseen release group matters most
// because the group drives the episode offset — the thing that decides whether
// the right episode gets downloaded at all. An unseen codec string is trivia
// by comparison: without this weighting a title with three novel quality tags
// would outrank one with a brand-new group.
const (
	wUnseenGroup     = 1.0
	wUnseenEpisode   = 0.6
	wUnseenQuality   = 0.2
	wUnseenStructure = 0.3
)

// novelty scores how much of a title the model has not seen before, 0..1, and
// lists what is new about it.
//
// This replaces ordering by the model's own uncertainty, which would ask the
// model to rate itself. Novelty is a measurable property of the data: either
// this group is in the known set or it is not. Every grade then teaches
// something, and when the list goes quiet there is genuinely nothing left to
// learn — a stopping signal the user can see.
func (s *Session) novelty(title string) (float64, []string) {
	r := release.Parse(title)
	score := 0.0
	var unseen []string

	group := r.Group
	if group == "" {
		group = "(none)"
	}
	if _, known := s.m.Offsets[group]; !known {
		score += wUnseenGroup
		unseen = append(unseen, "group "+group)
	}

	// An episode number outside the range already confirmed for this show.
	if raw := r.RawEpisode(); raw > 0 {
		novel := true
		for _, off := range s.m.KnownOffsets() {
			if ep := raw - off; ep >= 1 {
				novel = false
				break
			}
		}
		if novel {
			score += wUnseenEpisode
			unseen = append(unseen, "episode "+strconv.Itoa(raw))
		}
	}

	// Quality tokens the model has no rule about yet.
	for _, tok := range []string{r.Resolution, r.Codec, r.Source, r.Service, r.Audio, string(r.AudioKind)} {
		if tok == "" {
			continue
		}
		if !s.seenValue(tok) {
			score += wUnseenQuality
			unseen = append(unseen, tok)
			break // one is enough to make the title worth showing
		}
	}

	// A title shape not matching anything already graded: different word order
	// or punctuation usually means a different group's convention. The same
	// gate the matcher uses, so novelty and eligibility cannot disagree about
	// what counts as a match.
	if len(s.m.Alias) > 0 {
		if ok, _ := match.AliasGate(s.m.Aliases(), title); !ok {
			score += wUnseenStructure
			unseen = append(unseen, "unfamiliar title")
		}
	}

	if score > 1 {
		score = 1
	}
	return score, unseen
}

// seenValue reports whether a quality token has been graded this session.
func (s *Session) seenValue(v string) bool {
	return s.gradedTokens[strings.ToLower(v)]
}

// Propose returns the candidates worth grading, most informative first.
//
// Nothing is filtered out for being confidently resolved. A model that is
// confidently wrong is the worst failure mode, and hiding those is exactly how
// it goes unnoticed. Everything the alias search matched is offered; ordering
// decides what gets attention first.
//
// Ordering is by NOVELTY — how much of the title the model has not seen — not
// by the model's own uncertainty. Uncertainty asks the model to rate itself;
// novelty is a measurable property of the data. See novelty() for why that
// distinction matters.
func (s *Session) Propose(items []nyaa.Item, n int) []Candidate {
	var out []Candidate
	for _, it := range items {
		if it.InfoHash != "" && s.Asked[it.InfoHash] {
			continue
		}
		// Releases this show has already acted on — grabbed by the listener,
		// or confirmed in an earlier training session — carry nothing new.
		// Both origins are skipped here: a grabbed release teaches nothing,
		// and a confirmed one has already been worked through.
		if seenGrab, err := s.st.HasSeen(it.InfoHash, store.SeenGrab); err == nil && seenGrab {
			continue
		}
		if seenTrain, err := s.st.HasSeen(it.InfoHash, store.SeenTrain); err == nil && seenTrain {
			continue
		}
		if ok, _ := match.AliasGate(s.m.Aliases(), it.Title); !ok {
			continue
		}

		// Any season label, when the season's dates keep earlier seasons out:
		// a group that numbers the season differently from the schedule must
		// be shown to be taught. Without dates, an old season's releases
		// would flood the list, so the schedule's number is held to.
		res := match.Match(s.m, it.Title)
		if s.AnySeason {
			res = match.MatchAnySeason(s.m, it.Title)
		}
		if !res.Matched {
			continue
		}

		c := Candidate{Item: it, Episode: res.Episode, Why: res.Reason, SeasonNote: res.SeasonNote}
		c.Uncertainty = 1.0 - res.Confidence
		if res.Episode == 0 {
			// No number at all: nothing to be confident about.
			c.Uncertainty = 1.0
		}
		c.Novelty, c.Unseen = s.novelty(it.Title)
		out = append(out, c)
	}

	// Most novel first. Seeders break ties so that, between two equally
	// informative titles, the healthier one is offered — it is more likely to
	// still be there if the user wants to check it.
	sort.Slice(out, func(i, j int) bool {
		if out[i].Novelty != out[j].Novelty {
			return out[i].Novelty > out[j].Novelty
		}
		return out[i].Item.Seeders > out[j].Item.Seeders
	})
	if len(out) > n {
		out = out[:n]
	}
	return out
}

// Resolved returns releases the model matched on its own from a known group
// offset. Excluded from Propose; surfaced separately so the user can see the
// model applying what it has learned.
func (s *Session) Resolved(items []nyaa.Item, n int) []Candidate {
	var out []Candidate
	for _, it := range items {
		if ok, _ := match.AliasGate(s.m.Aliases(), it.Title); !ok {
			continue
		}
		res := match.Match(s.m, it.Title)
		if !res.Matched || !res.Confident() {
			continue
		}
		out = append(out, Candidate{Item: it, Episode: res.Episode, Why: res.Reason})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Item.Seeders > out[j].Item.Seeders
	})
	if len(out) > n {
		out = out[:n]
	}
	return out
}

// Accept records a positive answer and refits.
func (s *Session) Accept(c Candidate) error {
	s.Asked[c.Item.InfoHash] = true
	s.Accepted++

	r := release.Parse(c.Item.Title)
	raw := r.RawEpisode()
	if raw == 0 {
		// Nothing numeric to learn.
		return nil
	}
	group := r.Group
	if group == "" {
		group = "(none)"
	}
	s.m.Offsets[group] = raw - s.TargetEp
	s.learnSeason(group, r)
	s.m.Defaults = distinct(s.m.Offsets)
	return nil
}

// Reject records that a candidate is not this episode, so it is not proposed
// again this session. Quality verdicts are global rules set in advance —
// training never writes them — so the only thing a rejection teaches is
// "stop asking about this release".
func (s *Session) Reject(c Candidate) error {
	s.Asked[c.Item.InfoHash] = true
	s.Rejected++
	return nil
}

// Show exposes the working model so callers can match against it mid-session.
func (s *Session) Show() *match.MemShow { return s.m }

// MarkAsked records a release as seen, so it is not proposed again.
//
// Keyed by BOTH infohash and title: Propose filters on the infohash, but the
// quick-accept path (which parses a pasted title rather than a feed item)
// only has the title. Recording both means a confirmed release disappears
// from the candidate list however it was confirmed.
func (s *Session) MarkAsked(title string) {
	if title != "" {
		s.Asked[title] = true
	}
}

// MarkAskedItem records a feed item as seen, keyed the way Propose looks it
// up: by infohash, with the title as a fallback for items that have none.
func (s *Session) MarkAskedItem(item nyaa.Item) {
	if item.InfoHash != "" {
		s.Asked[item.InfoHash] = true
	}
	if item.Title != "" {
		s.Asked[item.Title] = true
	}
}

// Offsets returns the current per-group offsets, for display during training.
func (s *Session) Offsets() map[string]int {
	out := make(map[string]int, len(s.m.Offsets))
	for k, v := range s.m.Offsets {
		out[k] = v
	}
	return out
}

// Commit persists what the session learned.
//
// Aliases are not written here. The animeschedule page is the sole alias
// source: it publishes every name a show is known by, and names scraped from
// release titles have already poisoned one show's alias set with quality
// tokens ("1080p"), which made every release on the indexer eligible.
//
// Confirmed infohashes are recorded as seen, so a fresh session does not
// re-offer what the user already worked through.
func (s *Session) Commit() error {
	for g, off := range s.m.Offsets {
		if err := s.st.SetGroupOffset(s.show.ID, g, off, "training"); err != nil {
			return err
		}
	}
	for g, n := range s.m.Seasons {
		if err := s.st.SetGroupSeason(s.show.ID, g, n); err != nil {
			return err
		}
	}
	for hash := range s.Asked {
		// Asked holds both infohashes (40 hex chars) and titles; only
		// infohashes are meaningful across sessions. Anything else is a
		// title, which the seen table does not key on. Tagged SeenTrain:
		// the listener must still grab a confirmed release.
		if len(hash) == 40 && isHex(hash) {
			if err := s.st.MarkSeen(hash, s.show.ID, 0, store.SeenTrain); err != nil {
				return err
			}
		}
	}
	return nil
}

func distinct(m map[string]int) []int {
	seen := map[int]bool{}
	var out []int
	for _, v := range m {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	if len(out) == 0 {
		return []int{0}
	}
	sort.Ints(out)
	return out
}

// isHex reports whether a string is 40 hex characters — the shape of a
// torrent infohash. Asked holds titles too, and the seen table keys on
// infohash alone.
func isHex(s string) bool {
	for _, r := range s {
		isDigit := r >= '0' && r <= '9'
		isLower := r >= 'a' && r <= 'f'
		isUpper := r >= 'A' && r <= 'F'
		if !isDigit && !isLower && !isUpper {
			return false
		}
	}
	return true
}
