// Package listen polls Nyaa RSS feeds per show and decides what to grab.
//
// One feed per show, every poll, dedupe on infohash, match, filter, then hand
// the best candidate for each episode to the downloader. RSS covers 14-33
// days per show, so backfill after downtime is free — just read the feed.
package listen

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/Ebonhawk3829/kishizu/internal/adapt"
	"github.com/Ebonhawk3829/kishizu/internal/cycle"
	"github.com/Ebonhawk3829/kishizu/internal/debug"
	"github.com/Ebonhawk3829/kishizu/internal/episode"
	"github.com/Ebonhawk3829/kishizu/internal/match"
	"github.com/Ebonhawk3829/kishizu/internal/nyaa"
	"github.com/Ebonhawk3829/kishizu/internal/quality"
	"github.com/Ebonhawk3829/kishizu/internal/release"
	"github.com/Ebonhawk3829/kishizu/internal/store"
)

// Decision is what the listener decided about one release, and why.
//
// Every decision carries its reason: the log is the only witness when
// something goes wrong, so "skipped" without a why is not debuggable.
type Decision struct {
	Item       nyaa.Item
	ShowID     int64
	Show       string
	Episode    int
	Grab       bool
	Reason     string
	Confidence float64 // parsed is the title parsed once, with the learned vocabulary applied.
	// It is carried rather than re-derived because the ranking path needs the
	// same reading the reject gate used: ranking from a raw re-parse made a
	// release whose resolution was only readable via a learned token rank as
	// if it had a perfect one, since the empty-resolution penalty lookup
	// misses and contributes zero.
	parsed *release.Release
}

// Listener polls feeds and produces grab decisions.
type Listener struct {
	st *store.Store
	// indexer is where releases are searched for. Injected rather than read
	// from package state, so two listeners can query different indexers and
	// a test can point one at a local server.
	indexer *nyaa.Client
	// vocab is the learned title vocabulary, cached across shows and polls.
	// It is global: loading it per show per poll would be a full table scan
	// every tick for data that changes only when the user teaches it.
	vocab *adapt.Vocab
	// Policy is the quality policy applied to every release. It is global:
	// the same rules hold for every show, so it is set once rather than per
	// show.
	Policy *quality.Policy
	// OnUntrained, when set, is called for each show that has aired episode 1
	// but cannot hunt because no group offset is known. The listener does not
	// alert itself: notifying is the caller's concern, and the caller may want
	// to batch or debounce. Nil means no signal.
	//
	// Without this a show that premiered while the user was away sits inert
	// forever: it is never due (polling it would burn requests), so nothing
	// is downloaded and nothing alerts. The UI shows "needs training", but
	// the UI has to be looked at.
	OnUntrained func(show string)
	// Now is overridable in tests.
	Now func() time.Time
}

// New builds a Listener with the default quality policy.
func New(st *store.Store, indexer *nyaa.Client) *Listener {
	return NewWithPolicy(st, indexer, quality.Default())
}

// NewWithPolicy builds a Listener that applies a specific quality policy.
func NewWithPolicy(st *store.Store, indexer *nyaa.Client, p *quality.Policy) *Listener {
	if p == nil {
		p = quality.Default()
	}
	if indexer == nil {
		indexer = nyaa.NewDefault()
	}
	return &Listener{st: st, indexer: indexer, vocab: adapt.NewVocab(st), Policy: p, Now: time.Now}
}

// DueShows returns the shows whose RSS should be polled right now, with the
// interval each wants.
//
// A show is due when any of its episodes is hunting (aggressive rate) or
// no-release-found (slow safety net). Shows with no air date at all are polled
// on the legacy interval: without a schedule point there is no window to
// reason about, and polling is the safer default over silence.
//
// An UNTRAINED show is never due. Training is what teaches the per-group
// episode offsets, and without them the matcher has nothing to work with:
// offsetAgreement is 0 and no group is known, so confidence cannot reach the
// grab threshold no matter how good the release is. Polling such a show just
// burns requests to conclude what was already known. The UI surfaces these as
// "needs training" so they are visible rather than silently idle.
func (l *Listener) DueShows(legacy time.Duration) map[*store.Show]time.Duration {
	shows, err := l.st.ListShows()
	if err != nil {
		return nil
	}
	out := map[*store.Show]time.Duration{}
	now := l.Now()
	for _, sh := range shows {
		// A finished season adopted from SeaDex is never polled. It has no air
		// dates and no offsets, so every guard below would skip it by accident
		// or poll it aggressively with nothing to anchor the air-date check.
		if sh.Source == store.SourceSeaDex {
			debug.Log("%s: adopted from SeaDex, not polled", sh.CanonicalName)
			continue
		}
		// The schedule says the season has ended. This is the page's own
		// Status, not an inference from a missing countdown — a show on
		// hiatus has no countdown either, and must keep polling.
		// Finished and nothing owed is complete. Finished with an episode
		// still undownloaded keeps hunting: the schedule ending does not
		// mean every episode was found.
		if sh.Finished() && !l.st.Owed(sh.ID, now) {
			debug.Log("%s: complete, not polling", sh.CanonicalName)
			l.note(sh.ID, "show", "not polled: complete", "", 0, "", "")
			continue
		}
		// No air dates at all: nothing can be said about what has aired, so
		// nothing is owed and nothing is announced. A trained show is still
		// polled on the slow legacy interval, as a safety net; an untrained
		// one waits quietly — it is upcoming, not in need of training.
		if _, known := l.st.Released(sh.ID, now); !known {
			if l.isTrained(sh) {
				out[sh] = legacy
			} else {
				l.note(sh.ID, "show", "not polled: no air dates yet", "", 0, "", "")
			}
			continue
		}
		// The episode the hunt is on must have a row to be seen below. The
		// refresh creates one when the countdown moves, but a download landing
		// moves it too. Only an episode that has aired is given one.
		if l.st.Owed(sh.ID, now) {
			if err := l.st.MaterialiseAnchorEpisode(sh.ID); err != nil {
				debug.Log("due shows: %s: %v", sh.CanonicalName, err)
			}
		}
		eps, err := l.st.EpisodesForShow(sh.ID)
		if err != nil {
			// One bad show is skipped, but a systemic failure would skip all
			// of them and the poller would log "nothing due" — which looks
			// exactly like a quiet week. Logged so the difference is visible.
			debug.Log("due shows: %s: %v", sh.CanonicalName, err)
			continue
		}

		// The anchor is the show's single air-date fact: the next unaired
		// episode is next_ep and it airs at next_airs_at. Episodes beyond it
		// are not due yet; episodes before it are placed by their own state.
		anchorEp, anchor, err := l.st.NextEpisode(sh.ID)
		if err != nil {
			debug.Log("due shows: %s: %v", sh.CanonicalName, err)
			continue
		}

		var states []cycle.State
		for _, ep := range eps {
			states = append(states, cycle.StateOf(ep, anchorEp, anchor, now))
		}

		if d, ok := cycle.PollInterval(states); ok {
			// Only now does training matter: a dormant show costs nothing
			// either way.
			if !l.isTrained(sh) {
				debug.Log("%s: untrained, not polling", sh.CanonicalName)
				l.note(sh.ID, "show", "not polled: no group taught yet", "", 0, "", "")
				// Episode 1 has aired (a state past up-to-date exists, or the
				// anchor's air time has passed), so there is something to hunt
				// — the show just cannot hunt yet. That is worth a signal; an
				// unaired show is not.
				if l.OnUntrained != nil && l.hasAired(eps, anchor, now) {
					l.OnUntrained(sh.CanonicalName)
				}
				continue
			}
			out[sh] = d
			continue
		}
		if anchor == nil && l.isTrained(sh) {
			out[sh] = legacy
			continue
		}
		l.note(sh.ID, "show", "not polled: nothing due", "", 0, "", "")
	}
	return out
}

// isTrained reports whether a show has any learned group offsets.
//
// This is the same test the UI uses for its "untrained" badge, kept in one
// place so the two cannot drift: a show is trained once at least one release
// group's numbering convention is known.
func (l *Listener) isTrained(sh *store.Show) bool {
	offsets, err := l.st.GroupOffsets(sh.ID)
	if err != nil {
		// Fail closed. An untrained show polls and matches nothing, which is
		// wasteful but harmless; a show wrongly believed trained could grab
		// the wrong episode.
		debug.Log("%s: offsets lookup failed: %v", sh.CanonicalName, err)
		return false
	}
	return len(offsets) > 0
}

// hasAired reports whether episode 1 of this show has aired. Any one of
// three proofs settles it: an episode row past wanted (a release was seen),
// the site's countdown pointing past ep1 (the site advances the cursor only
// because the premiere aired), or the effective anchor's air time in the
// past. An announced-but-unscheduled show has none of these, and there is
// nothing to train on yet.
func (l *Listener) hasAired(eps []*store.Episode, anchor *time.Time, now time.Time) bool {
	for _, ep := range eps {
		if ep.Number != 1 {
			continue
		}
		switch episode.ParseState(string(ep.State)) {
		case episode.Downloading, episode.Downloaded, episode.Watched, episode.Deleted, episode.Missing:
			return true
		}
	}
	if len(eps) > 0 {
		if siteN, _, err := l.st.SiteNextEpisode(eps[0].ShowID); err == nil && siteN > 1 {
			return true
		}
	}
	return anchor != nil && anchor.Before(now)
}

// PollShow fetches one show's feed and evaluates each item.
//
// Query on every alias, not just the canonical name: Nyaa's search is a plain
// substring match, so a long specific name misses groups that write the title
// differently. Results are merged and deduplicated on infohash.
func (l *Listener) PollShow(ctx context.Context, sh *store.Show) ([]Decision, error) {
	urls := l.indexer.FeedURLsFor(sh.CanonicalName, sh.Aliases)
	items, results, err := l.indexer.FetchReport(ctx, urls)
	failed := 0
	for _, r := range results {
		detail := fmt.Sprintf("%d results", r.Count)
		if r.Err != nil {
			failed++
			detail = "failed: " + r.Err.Error()
		}
		l.note(sh.ID, "search", r.Query, "", 0, "", detail)
	}
	if err != nil {
		return nil, err
	}
	// A partial outage is not an error — the surviving feeds are still worth
	// evaluating — but it is not silence either: a show whose only working
	// alias failed would otherwise look identical to a show with no releases.
	if failed > 0 {
		debug.Log("%s: %d of %d feeds failed", sh.CanonicalName, failed, len(urls))
	}

	m, err := l.vocab.Show(l.st, sh)
	if err != nil {
		return nil, err
	}

	var out []Decision
	found := 0
	for _, it := range items {
		d := l.evaluate(sh, m, it)
		if !strings.HasPrefix(d.Reason, reasonNotShow) {
			found++
		}
		// Every decision is logged in debug mode, including the rejections.
		// "Why was this not grabbed" is the question a live run always asks,
		// and the reason is already computed — it just needs surfacing.
		debug.Trace(fmt.Sprintf("%s ep%d %s", sh.CanonicalName, d.Episode, truncate(it.Title, 60)),
			map[bool]string{true: "GRAB", false: "skip"}[d.Grab]+": "+d.Reason)
		// A release already acted on keeps the record of what was done with
		// it; re-noting it as "already seen" every poll would overwrite that.
		if d.Reason != reasonSeen {
			l.noteRelease(d, map[bool]string{true: "eligible", false: "skip"}[d.Grab], d.Reason)
		}
		out = append(out, d)
	}
	outcome := "some"
	if found == 0 {
		outcome = "none"
	}
	l.note(sh.ID, "show", store.JournalFound, "", 0, outcome,
		fmt.Sprintf("%d of %d results were this show", found, len(items)))
	return out, nil
}

// reasonNotShow prefixes the reason for a release that is a different show.
const reasonNotShow = "not this show"

// note writes one line to the decision record. Best-effort: the record
// explains decisions after the fact and must never stop one being made.
func (l *Listener) note(showID int64, kind, subject, title string, ep int, outcome, detail string) {
	if err := l.st.Journal(showID, kind, subject, title, ep, outcome, detail); err != nil {
		debug.Log("journal: %v", err)
	}
}

// reasonSeen is the skip reason for a release already acted on.
const reasonSeen = "already seen"

// noteRelease records what was decided about one release.
func (l *Listener) noteRelease(d Decision, outcome, why string) {
	key := d.Item.InfoHash
	if key == "" {
		key = d.Item.Title
	}
	l.note(d.ShowID, "release", key, d.Item.Title, d.Episode, outcome, why)
}

// truncate shortens a title for logging.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// evaluate applies the full pipeline to one release: dedupe, match, episode
// latch, global rules.
func (l *Listener) evaluate(sh *store.Show, m *adapt.Show, it nyaa.Item) Decision {
	d := Decision{Item: it, ShowID: sh.ID, Show: sh.CanonicalName}

	// 1. Dedupe on infohash — but only on rows the listener itself wrote.
	// Training also records confirms here, and a confirmed release is
	// exactly the one that should be grabbed.
	if seen, err := l.st.HasSeen(it.InfoHash, store.SeenGrab); err != nil {
		d.Reason = fmt.Sprintf("seen check: %v", err)
		return d
	} else if seen {
		d.Reason = reasonSeen
		return d
	}

	// 2. Match against the show.
	res := match.Match(m, it.Title)
	if !res.Matched {
		d.Reason = reasonNotShow + ": " + res.Reason
		return d
	}
	d.Episode = res.Episode
	d.Confidence = res.Confidence

	// 3. Episode state guards. This is the resurrection guard: a watched or
	// deleted episode is never re-grabbed, no matter how good the release is.
	if res.Episode > 0 {
		ep, err := l.st.GetEpisode(sh.ID, res.Episode)
		if err != nil {
			d.Reason = fmt.Sprintf("episode lookup: %v", err)
			return d
		}
		if ep != nil && !episode.ParseState(string(ep.State)).MayAutoGrab() {
			d.Reason = fmt.Sprintf("episode %d is %s, not grabbable", res.Episode, ep.State)
			return d
		}
	}

	// 4. Global rules, parsed through the learned vocabulary so a token the
	// parser does not know still reads. These hold for every show and are the
	// whole quality policy: batch and unreadable/sub-floor resolutions are
	// rejected; codec, dub and uncensored are ranked later.
	//
	// The parse is kept on the decision: the ranking path reads the same
	// release, parsed the same way, so a learned-token release ranks on
	// its real attributes everywhere.
	r := m.Parse(it.Title)
	d.parsed = &r
	if rejected, why := l.Policy.Reject(&r); rejected {
		d.Reason = why
		return d
	}

	// 5. Episode must be readable. A release whose episode number cannot be
	// read cannot be grabbed: there is nothing to record it against, and
	// the per-episode guards above all key on the episode number.
	if res.Episode <= 0 {
		d.Reason = "episode unreadable, cannot grab"
		return d
	}

	// 6. Season guard. A release published before this season began is from
	// an earlier season or the back catalogue, whatever number it carries.
	// Lower bound only: v2 re-uploads and remakes land late and are good
	// candidates.
	if !l.airDateOK(sh, it) {
		d.Reason = "published before this season started"
		return d
	}

	// 7. Confidence gate. Below this the model is guessing, and a wrong guess
	// downloads the wrong episode — worse than downloading nothing.
	if res.Confidence < match.ConfidentThreshold {
		d.Reason = fmt.Sprintf("confidence %.2f below %.2f", res.Confidence, match.ConfidentThreshold)
		return d
	}

	d.Grab = true
	d.Reason = res.Reason
	return d
}

// seasonSlack is how far before the estimated season start a release may be
// published and still count. The estimate projects back a week per episode,
// so a skipped week or two makes it late; two weeks covers that, and a
// previous season is months earlier.
const seasonSlack = 14 * 24 * time.Hour

// airDateOK reports whether a release was published after this season began.
//
// The cut-off is the same for every episode: the season start, less slack.
// It does not move with what has been downloaded or watched, so an episode
// owed for weeks is judged exactly as it was the day it aired. Shows with no
// schedule point are always accepted: the guard must never block a good grab
// on missing data.
func (l *Listener) airDateOK(sh *store.Show, it nyaa.Item) bool {
	if it.PubDate.IsZero() {
		return true
	}
	start := l.st.SeasonStart(sh.ID)
	if start == nil {
		return true
	}
	return !it.PubDate.Before(start.Add(-seasonSlack))
}

// Best picks the highest-ranked candidate per episode from a set of grab
// decisions.
//
// Ordering: group preference (global, set in advance), then the global rules,
// then seeders, then recency. Group comes first because which group posted a
// release says more about its quality than any attribute of the file does.
func (l *Listener) Best(decisions []Decision) []Decision {
	// Only grabs, and only one per (show, episode).
	byEp := map[string]Decision{}
	for _, d := range decisions {
		if !d.Grab || d.Episode <= 0 {
			continue
		}
		key := fmt.Sprintf("%d:%d", d.ShowID, d.Episode)
		if cur, ok := byEp[key]; !ok || l.better(d, cur) {
			byEp[key] = d
		}
	}

	out := make([]Decision, 0, len(byEp))
	for _, d := range byEp {
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ShowID != out[j].ShowID {
			return out[i].ShowID < out[j].ShowID
		}
		return out[i].Episode < out[j].Episode
	})
	return out
}

// better reports whether candidate a beats the current pick.
//
// Ordering is: group preference (global order), then the global rules, then
// seeders, then recency. The policy is global and set in advance; training
// never writes it.
func (l *Listener) better(a, b Decision) bool {
	ga := l.groupRankOf(a)
	gb := l.groupRankOf(b)
	if ga != gb {
		return ga < gb
	}
	ra, rb := l.ruleRank(a), l.ruleRank(b)
	if ra != rb {
		return ra < rb
	}
	if a.Item.Seeders != b.Item.Seeders {
		return a.Item.Seeders > b.Item.Seeders
	}
	return a.Item.PubDate.After(b.Item.PubDate)
}

// groupRankOf is where a release's group sits in the global preferred order.
// Unlisted groups sort last but are not excluded — the order is a ranking,
// not an allowlist.
func (l *Listener) groupRankOf(d Decision) int {
	return l.Policy.GroupRank(d.parsedRelease().Group)
}

// ruleRank scores a release against the global rules: codec, resolution, dub
// and uncensored. Lower is better.
//
// These are constants, not per-release grades: batches and dubs are unwanted
// and x264 beats a re-encoded x265 for every show, so the policy is global.
func (l *Listener) ruleRank(d Decision) int {
	r := d.parsedRelease()
	return l.Policy.Rank(&r)
}

// parsedRelease returns the decision's vocab-applied parse, parsing on demand
// for decisions built without one — tests construct Decisions by hand, and a
// hand-built decision has no parse attached. The vocabulary is not available
// here, so such a decision ranks on the raw parse; every decision that went
// through evaluate carries the real one.
func (d Decision) parsedRelease() release.Release {
	if d.parsed != nil {
		return *d.parsed
	}
	r := release.Parse(d.Item.Title)
	return r
}

// Best reduces grab decisions to one per episode, keeping the best-ranked
// candidate for each.

// FilterPreferences reduces grab decisions to one per (show, episode), keeping
// the best-ranked candidate.
//
// Called by the run loop, which hands off exactly one release per episode.
func (l *Listener) FilterPreferences(decisions []Decision) []Decision {
	var out []Decision
	byShow := map[int64][]Decision{}
	for _, d := range decisions {
		if d.Grab {
			byShow[d.ShowID] = append(byShow[d.ShowID], d)
		}
	}
	for _, ds := range byShow {
		best := l.Best(ds)
		chosen := map[string]bool{}
		for _, d := range best {
			chosen[d.Item.InfoHash+d.Item.Title] = true
		}
		for _, d := range ds {
			if !chosen[d.Item.InfoHash+d.Item.Title] {
				l.noteRelease(d, "skip", "another release was preferred for this episode")
			}
		}
		out = append(out, best...)
	}
	return out
}

// MarkGrabbed records that a release was handed off, so it is not re-grabbed,
// and advances the schedule pointer: the schedule's next-episode point is held
// until a download confirms that episode is real.
func (l *Listener) MarkGrabbed(d Decision) error {
	if err := l.st.MarkSeen(d.Item.InfoHash, d.ShowID, d.Episode, store.SeenGrab); err != nil {
		return err
	}
	l.noteRelease(d, "downloaded", "handed to the downloader: "+d.Reason)
	return l.st.UpsertEpisode(d.ShowID, d.Episode, episode.Downloading, d.Item.InfoHash, d.Item.Title)
}
