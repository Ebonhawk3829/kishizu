// Package web serves the single-page UI and the JSON API behind it.
//
// Standard library only: net/http plus html/template. No framework, no
// build step, no npm.
package web

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Ebonhawk3829/kishizu/internal/names"
	"github.com/Ebonhawk3829/kishizu/internal/quality"
	"html/template"
	"log"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/Ebonhawk3829/kishizu/internal/adapt"
	"github.com/Ebonhawk3829/kishizu/internal/art"
	"github.com/Ebonhawk3829/kishizu/internal/cycle"
	"github.com/Ebonhawk3829/kishizu/internal/debug"
	"github.com/Ebonhawk3829/kishizu/internal/download"
	"github.com/Ebonhawk3829/kishizu/internal/episode"
	"github.com/Ebonhawk3829/kishizu/internal/notify"
	"github.com/Ebonhawk3829/kishizu/internal/nyaa"
	"github.com/Ebonhawk3829/kishizu/internal/schedule"
	"github.com/Ebonhawk3829/kishizu/internal/store"
	"github.com/Ebonhawk3829/kishizu/internal/version"
	"github.com/Ebonhawk3829/kishizu/internal/watch"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed img/kishizu_logo_512.png
var logoFS embed.FS

// logoData is the raw PNG, read once at init.
var logoData = func() []byte {
	b, err := logoFS.ReadFile("img/kishizu_logo_512.png")
	if err != nil {
		return nil
	}
	return b
}()

// Server holds the dependencies the handlers need.
type Server struct {
	st    *store.Store
	tmpl  *template.Template
	watch *watch.Handler
	// notifier is optional; nil disables notifications.
	notifier notify.Notifier
	// art caches cover art on disk so the UI does not depend on the
	// schedule's CDN at page-load time. Optional; nil means no art.
	art *art.Cache
	// vocab holds the learned title vocabulary, so a release written in an
	// unexpected spelling still resolves. Never nil after New.
	vocab *adapt.Vocab
	// session is the in-flight training state. Single-flight by design; the
	// mutex makes that real under concurrent requests.
	session trainSession
	// adopt holds what an adoption needs that the store does not have: where
	// the downloader should put the download, where the library is, and how
	// to reach the downloader. Set by SetAdopt; adoption is disabled until
	// then.
	adopt adoptConfig
	// timetable caches the seasonal schedule for the browse list. Nil means
	// browsing is unavailable.
	timetable *schedule.Cache
	// configPath is the configuration file, for the settings UI. Empty means
	// configuration cannot be read or written.
	configPath string
	// indexer is where releases are searched for, for the training
	// endpoints. Injected so training queries the same indexer the
	// listener polls: learned offsets must describe releases the
	// pipeline actually sees.
	indexer *nyaa.Client
	// downloaderURL is the torrent client's web address, shown as a link
	// when a download needs manual attention. Empty means no link.
	downloaderURL string
	// refreshShow re-fetches one show's schedule page and applies what it
	// publishes. Wired by main to the same logic the daily refresh runs;
	// nil means the hook is unavailable and watch signals skip it.
	refreshShow func(showID int64)
	// policy is the quality policy the listener applies, so training can say
	// which lines would be downloaded. Defaults to quality.Default().
	policy *quality.Policy
}

// SetPolicy wires the quality policy the listener uses.
func (s *Server) SetPolicy(p *quality.Policy) { s.policy = p }

// qualityPolicy returns the wired policy, or the default.
func (s *Server) qualityPolicy() *quality.Policy {
	if s.policy != nil {
		return s.policy
	}
	return quality.Default()
}

// SetRefreshShow wires the per-show schedule refresh. Watch signals fire it
// for the show just watched, so a season the site just marked Finished is
// reclassified in seconds rather than at the next daily pass.
func (s *Server) SetRefreshShow(fn func(showID int64)) { s.refreshShow = fn }

// SetIndexer sets the indexer used by the training endpoints. Training must
// query the same indexer the listener polls, so learned offsets describe
// releases the pipeline actually sees.
func (s *Server) SetIndexer(c *nyaa.Client) { s.indexer = c }

// adoptConfig is the deployment-specific half of an adoption.
type adoptConfig struct {
	staging    string
	library    string
	downloader download.Downloader
}

// SetAdopt enables adopting finished seasons from the web UI.
//
// Adoption needs the downloader and the library root to file episodes; the
// endpoints return an error when it is not configured, so adoption never
// creates episode rows that cannot resolve.
func (s *Server) SetAdopt(staging, library string, dl download.Downloader) {
	s.adopt = adoptConfig{staging: staging, library: library, downloader: dl}
}

// New builds the server and parses the embedded templates.
func New(st *store.Store) (*Server, error) {
	tmpl, err := template.ParseFS(templateFS, "templates/*.html")
	if err != nil {
		return nil, fmt.Errorf("parse templates: %w", err)
	}
	srv := &Server{st: st, tmpl: tmpl, vocab: adapt.NewVocab(st)}
	return srv, nil
}

// SetWatch attaches the watch handler. Optional: without it, /api/watched
// still records state but cannot sweep files.
func (s *Server) SetWatch(h *watch.Handler) { s.watch = h }

// SetNotifier attaches the notifier for user-visible alerts.
func (s *Server) SetNotifier(c notify.Notifier) { s.notifier = c }

// SetDownloaderURL records the torrent client's web address, for the link the
// UI shows when a download needs manual attention. Empty disables the link.
func (s *Server) SetDownloaderURL(u string) { s.downloaderURL = u }

// SetArt attaches the cover-art cache. Without it the UI falls back to the
// remote URLs, which works but keeps the CDN dependency.
func (s *Server) SetArt(c *art.Cache) { s.art = c }

// Handler returns the routed mux.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /", s.handleIndex)
	// The logo, embedded so the binary stays self-contained.
	mux.HandleFunc("GET /static/logo.png", func(w http.ResponseWriter, r *http.Request) {
		if len(logoData) == 0 {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "public, max-age=86400")
		w.Header().Set("Content-Type", "image/png")
		// A failed logo write is a broken image in the browser; there is no
		// handler-level recovery worth adding.
		_, _ = w.Write(logoData)
	})
	// Cached cover art, served from disk so the browser never reaches the
	// schedule's CDN.
	if s.art != nil {
		mux.Handle("GET /art/", http.StripPrefix("/art/",
			http.FileServer(http.Dir(s.art.Dir()))))
	}
	mux.HandleFunc("GET /shows", s.handleListShows)
	// Adding a show from the UI. Seeding from kishizu.yaml still works and
	// updates aliases for existing shows, so the two paths coexist.
	mux.HandleFunc("POST /api/shows", s.handleAddShow)
	// Resolving a show's page without adding it, so the UI can offer the
	// mid-season backfill choice before anything is created. Read-only.
	mux.HandleFunc("POST /api/shows/preview", s.handlePreviewShow)
	// Removing a show, for when a season ends or was added by mistake.
	mux.HandleFunc("DELETE /api/shows", s.handleDeleteShow)
	// A show's names: what it is searched for and matched by.
	mux.HandleFunc("GET /api/shows/{id}/names", s.handleNames)
	mux.HandleFunc("POST /api/shows/{id}/names", s.handleAddName)
	mux.HandleFunc("POST /api/shows/{id}/rename", s.handleRename)
	mux.HandleFunc("DELETE /api/shows/{id}/names", s.handleRemoveName)
	mux.HandleFunc("POST /api/train/start", s.handleTrainStart)
	mux.HandleFunc("GET /api/train/state", s.handleTrainState)
	mux.HandleFunc("POST /api/train/commit", s.handleTrainCommit)
	mux.HandleFunc("POST /api/train/reset", s.handleTrainReset)
	mux.HandleFunc("POST /api/train/vocab", s.handleTrainVocab)
	mux.HandleFunc("POST /api/train/inspect", s.handleTrainInspect)
	mux.HandleFunc("POST /api/train/grade", s.handleTrainGrade)
	mux.HandleFunc("POST /api/train/accept-all", s.handleTrainAcceptAll)

	// Watch signal from a player script, and manual marking from the UI.
	mux.HandleFunc("POST /api/watched", s.handleWatched)
	mux.HandleFunc("POST /api/watched/verify", s.handleWatchedVerify)
	mux.HandleFunc("POST /api/watched-up-to", s.handleWatchedUpTo)
	// Watch events from media servers: Jellyfin, Plex and Emby. Same core
	// as /api/watched, translated from each server's payload shape.
	mux.HandleFunc("POST /api/webhook", s.handleWebhook)
	// Manual state override, for episodes obtained outside kishizu.
	// Adopting a finished season from releases.moe. Preview returns the
	// proposed plan; adopt performs a confirmed one.
	mux.HandleFunc("POST /api/adopt/preview", s.handleAdoptPreview)
	mux.HandleFunc("POST /api/adopt", s.handleAdopt)

	mux.HandleFunc("POST /api/set-state", s.handleSetState)
	// Deliberate re-download: the only way out of a terminal state.
	mux.HandleFunc("POST /api/unlatch", s.handleUnlatch)

	// Stats for a homepage widget, and debug for troubleshooting.
	mux.HandleFunc("GET /api/stats", s.handleStats)
	// Dashboard summary: status plus the next air time. Smaller than /stats
	// and shaped for a widget.
	mux.HandleFunc("GET /api/summary", s.handleSummary)
	// Week schedule: every episode with a known air time in a window,
	// shaped for a dashboard grid. /api/summary only exposes the single
	// soonest episode, which cannot answer "what airs this week".
	mux.HandleFunc("GET /api/schedule", s.handleSchedule)
	mux.HandleFunc("GET /api/debug", s.handleDebug)
	// Runtime debug toggle, so verbose logging can be switched on during a
	// live run without a restart.
	mux.HandleFunc("POST /api/debug", s.handleDebugToggle)

	// Browsing the seasonal timetable, so a show can be picked from a list
	// rather than only added by pasting a URL.
	mux.HandleFunc("GET /api/timetable", s.handleTimetable)

	// Configuration: read the effective settings, and write them back.
	mux.HandleFunc("GET /api/config", s.handleGetConfig)
	mux.HandleFunc("POST /api/config", s.handleSaveConfig)
	// One small preference, saved on toggle. The settings modal saves the
	// whole file; this exists because the browse toggle is a click-anywhere
	// control, and making it wait on a full round-trip of every setting would
	// make a display choice feel like a form submission.
	mux.HandleFunc("POST /api/config/browse-title", s.handleBrowseTitle)

	// Liveness for container orchestration. Separate from /api/summary
	// because a healthcheck must not depend on the database or the network:
	// a slow Nyaa poll should never mark the container unhealthy.
	mux.HandleFunc("GET /healthz", s.handleHealth)

	return mux
}

// handleHealth reports that the process is up.
//
// Checks nothing external: a slow upstream must not mark a working
// container unhealthy. kishizu keeps running when an upstream is down.
func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	// No caching: a healthcheck that reads a stale 200 is worse than useless.
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, map[string]any{"status": "ok", "version": version.String()})
}

// handleTimetable serves the seasonal timetable for the browse list.
//
// Reads the cache and nothing else. The snapshot is written by a weekly
// background job, so opening browse costs no network I/O and the list is
// available when animeschedule is unreachable. ?refresh=1 is the manual
// exception, for when the user wants it now.
//
// ?q= filters by substring. Filtering happens server-side so the same list
// works from the command line, and so the client does not have to hold the
// whole season to search it.
//
// A show already being tracked is marked, so the browse list does not offer
// something the user is already watching.
func (s *Server) handleTimetable(w http.ResponseWriter, r *http.Request) {
	if s.timetable == nil {
		writeErr(w, http.StatusNotImplemented,
			fmt.Errorf("browsing is not configured on this server"))
		return
	}
	force := r.URL.Query().Get("refresh") == "1"

	var tt *schedule.Timetable
	var err error
	if force {
		tt, err = s.timetable.Refresh(nil)
	} else {
		tt, err = s.timetable.Get()
	}
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	if tt == nil {
		writeErr(w, http.StatusServiceUnavailable,
			fmt.Errorf("the season list has not been fetched yet"))
		return
	}

	// Which of these are already tracked, by slug.
	tracked := map[string]bool{}
	if shows, serr := s.st.ListShows(); serr == nil {
		for _, sh := range shows {
			if sh.Slug != "" {
				tracked[sh.Slug] = true
			}
		}
	}

	// Which name the list displays. The filter matches both regardless, so
	// this never changes what is findable — only what is on screen.
	//
	// Read from the database, where the toggle writes it. The config file
	// still holds the pre-toggle value until the next save, so the database
	// is the only source that reflects the click that just happened.
	pref := s.browseTitle()

	entries := tt.Search(r.URL.Query().Get("q"))
	out := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		out = append(out, map[string]any{
			"slug":          e.Slug,
			"title":         e.DisplayTitle(pref),
			"romaji":        e.Title,
			"english":       e.EnglishTitle,
			"image":         e.ImageURL,
			"airs_at":       airsAtString(e.AirsAt),
			"tracked":       tracked[e.Slug],
			"english_known": e.EnglishTitle != "",
		})
	}
	writeJSON(w, map[string]any{
		"fetched":  tt.Fetched.Format(time.RFC3339),
		"enriched": tt.Enriched.Format(time.RFC3339),
		"title":    string(pref),
		"count":    len(out),
		"entries":  out,
	})
}

// airsAtString renders an air time for JSON, or "" when there is none.
func airsAtString(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(time.RFC3339)
}

// handleSetState forces an episode into a state, bypassing the latch.
//
// For episodes obtained outside kishizu: the user already has files on their
// PC that the tool never downloaded, so those episodes sit in "wanted" and
// keep being hunted. Marking them "downloaded" tells the truth — they are
// on disk, waiting to be watched — and stops the pointless hunting.
//
// This is a correction, not a lifecycle event, so the latch does not apply.
// It still refuses to move a terminal episode (watched/deleted) backwards:
// those episodes are consumed.
func (s *Server) handleSetState(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ShowID  int64  `json:"show_id"`
		Episode int    `json:"episode"`
		State   string `json:"state"`
		Path    string `json:"path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	want := episode.ParseState(req.State)
	switch want {
	case episode.Wanted, episode.Downloading, episode.Downloaded, episode.Blocked:
	default:
		writeErr(w, http.StatusBadRequest,
			fmt.Errorf("state %q cannot be set manually; use /api/watched for watched", req.State))
		return
	}
	if req.ShowID == 0 || req.Episode == 0 {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("show_id and episode are required"))
		return
	}

	// Terminal episodes are consumed; rewinding one resurrects something
	// the user already finished.
	if cur, err := s.st.GetEpisode(req.ShowID, req.Episode); err == nil && cur != nil {
		if episode.ParseState(string(cur.State)).Terminal() {
			writeErr(w, http.StatusConflict,
				fmt.Errorf("episode %d is %s (terminal); not overriding", req.Episode, cur.State))
			return
		}
	}

	if err := s.st.SetEpisodeState(req.ShowID, req.Episode, want); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if req.Path != "" {
		if err := s.st.SetFilePath(req.ShowID, req.Episode, req.Path); err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
	}
	log.Printf("set-state: show %d ep %d -> %s", req.ShowID, req.Episode, want)
	writeJSON(w, map[string]any{
		"show_id": req.ShowID, "episode": req.Episode, "state": string(want),
	})
}

// handleUnlatch resets an episode to wanted so it can be grabbed again.
//
// The "accident, redownload" path: the user deleted a file early, or wants
// something back they already watched. User-initiated only: the latch is
// what makes the resurrection guard hold, so no automatic path may bypass it.
func (s *Server) handleUnlatch(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ShowID  int64 `json:"show_id"`
		Episode int   `json:"episode"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if req.ShowID == 0 || req.Episode == 0 {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("show_id and episode are required"))
		return
	}
	if err := s.st.Unlatch(req.ShowID, req.Episode); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	// Answer with what is stored: a blocked episode stays blocked.
	ep, err := s.st.GetEpisode(req.ShowID, req.Episode)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	log.Printf("unlatch: show %d ep %d -> %s", req.ShowID, req.Episode, ep.State)
	writeJSON(w, map[string]any{
		"show_id": req.ShowID, "episode": req.Episode, "state": ep.State,
	})
}

// handleWatchedUpTo latches episodes 1..n as watched, for first runs of a
// newly added show: the user has already seen those episodes, and marking
// them keeps the listener from grabbing them again.
func (s *Server) handleWatchedUpTo(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ShowID int64 `json:"show_id"`
		UpTo   int   `json:"up_to"`
		// Force overrides the in-flight guard, for a download that got stuck
		// and will never complete. The UI sets this when the user confirms
		// they want to mark a downloading episode watched anyway.
		Force bool `json:"force"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	sh, err := s.st.GetShow(req.ShowID)
	if err != nil || sh == nil {
		writeErr(w, http.StatusNotFound, fmt.Errorf("show %d not found", req.ShowID))
		return
	}
	if req.UpTo < 0 {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("up_to must be >= 0"))
		return
	}
	marked, err := s.st.MarkWatchedUpTo(sh.ID, req.UpTo, req.Force)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	// Watching is progress, so the sweep runs now rather than waiting for
	// the next tick. The anchor itself is the daily refresh's to move — the
	// site's countdown is the authority on when the next episode airs, and
	// simulating its advance is what produced phantom dashboard entries.
	s.sweepAfter()
	log.Printf("watched-up-to: %s episodes 1..%d (%d newly latched)", sh.CanonicalName, req.UpTo, marked)
	writeJSON(w, map[string]any{
		"show": sh.CanonicalName, "up_to": req.UpTo, "newly_marked": marked,
	})
}

// handleSummary answers the two questions a dashboard needs: is there
// anything to watch, and when is the next episode due?
//
// The per-state counts remain available at /api/stats; at a glance "64
// watched" says little about whether there is anything to do. This reduces
// the show list to a status and a next air time, which is what a widget has
// room for.
func (s *Server) handleSummary(w http.ResponseWriter, r *http.Request) {
	shows, err := s.st.ListShows()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}

	now := time.Now()
	ready, downloading, hunting, missing := 0, 0, 0, 0
	var next struct {
		Name   string
		Ep     int
		AirsAt time.Time
	}

	for _, sh := range shows {
		eps, err := s.st.EpisodesForShow(sh.ID)
		if err != nil {
			continue
		}
		// The anchor is the show's single air-date fact.
		anchorEp, anchor, err := s.st.NextEpisode(sh.ID)
		if err != nil {
			continue
		}
		for _, ep := range eps {
			switch cycle.StateOf(ep, anchorEp, anchor, now) {
			case cycle.ReadyToWatch:
				ready++
			case cycle.Downloading:
				downloading++
			case cycle.Hunting:
				hunting++
			case cycle.Missing, cycle.NoReleaseFound:
				missing++
			}
		}

		// The soonest future anchor across all shows wins.
		n, at, err := s.st.NextEpisode(sh.ID)
		if err != nil || at == nil || n <= 0 {
			continue
		}
		if !at.After(now) {
			continue
		}
		if next.Name == "" || at.Before(next.AirsAt) {
			next.Name, next.Ep, next.AirsAt = sh.CanonicalName, n, *at
		}
	}

	status := "All up to date"
	if missing > 0 {
		status = fmt.Sprintf("%d need attention", missing)
	} else if ready > 0 {
		status = fmt.Sprintf("%d to watch", ready)
	} else if downloading > 0 {
		status = fmt.Sprintf("%d downloading", downloading)
	} else if hunting > 0 {
		status = "Hunting for releases"
	}

	out := map[string]any{
		"status":      status,
		"ready":       ready,
		"downloading": downloading,
		"hunting":     hunting,
		"missing":     missing,
		"upToDate":    ready == 0 && downloading == 0 && hunting == 0 && missing == 0,
		// Reported here as well as on /healthz so a widget can show which
		// build it is talking to without a second request.
		"version": version.String(),
		// The torrent client's address, for the link the UI shows on a
		// downloading card. Empty when the client has no web UI, in which
		// case the UI shows no link rather than a dead one.
		"downloader_url": s.downloaderURL,
	}
	if next.Name != "" {
		out["next"] = map[string]any{
			"show":    next.Name,
			"episode": next.Ep,
			"airs_at": next.AirsAt.Format(time.RFC3339),
		}
	}
	writeJSON(w, out)
}

// handleSchedule serves every episode with a known air time inside a
// window, across all tracked shows, sorted by air time.
//
// The window comes from ?from= and ?to= as RFC3339 timestamps, defaulting
// to now → now+7d. A default window means a bare curl gets "the coming
// week" rather than an error or an unbounded dump.
//
// Each show contributes at most one entry: its anchor, the next unaired
// episode. The site publishes the countdown as its only air-date fact, so
// anything more would simulate a schedule and produce phantom entries. A
// show whose anchor is missing or outside the window contributes nothing.
//
// This reads the database and nothing else — no schedule fetch, no network
// I/O — so a dashboard widget renders even when animeschedule is
// unreachable.
//
// The state is the same cycle.StateOf the summary uses, so a widget colors
// "ready to watch" and "hunting" identically to the rest of the UI.
func (s *Server) handleSchedule(w http.ResponseWriter, r *http.Request) {
	now := time.Now()

	from := now
	if v := r.URL.Query().Get("from"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("from: %w", err))
			return
		}
		from = t
	}
	to := from.Add(7 * 24 * time.Hour)
	if v := r.URL.Query().Get("to"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("to: %w", err))
			return
		}
		to = t
	}
	if to.Before(from) {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("to precedes from"))
		return
	}

	shows, err := s.st.ListShows()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}

	type entry struct {
		Show    string      `json:"show"`
		Episode int         `json:"episode"`
		AirsAt  string      `json:"airs_at"`
		State   cycle.State `json:"state"`
	}
	eps := []entry{}
	for _, sh := range shows {
		// The timetable answers "what airs this week" from the site's
		// countdown. The watch-gated anchor sits at the user's progress and
		// can be behind the season, which is the listener's business rather
		// than the calendar's.
		n, at, err := s.st.SiteNextEpisode(sh.ID)
		if err != nil || at == nil || n <= 0 {
			continue
		}
		if at.Before(from) || at.After(to) {
			continue
		}
		// The anchor episode's state comes from its own row when one exists
		// (it may already be downloading), and from the anchor alone when it
		// does not: an unaired episode has no row until something happens to
		// it.
		//
		// A terminal state (watched/deleted) means the episode is done even
		// though the daily refresh can leave the anchor stale for up to 24h;
		// the watch state is current. A finished episode is not "coming".
		ep, err := s.st.GetEpisode(sh.ID, n)
		if err != nil {
			continue
		}
		if ep != nil && episode.ParseState(string(ep.State)).Terminal() {
			continue
		}
		state := cycle.Hunting
		if ep != nil {
			state = cycle.StateOf(ep, n, at, now)
		} else if at.After(now) {
			state = cycle.UpToDate
		}
		eps = append(eps, entry{
			Show:    sh.CanonicalName,
			Episode: n,
			AirsAt:  at.Format(time.RFC3339),
			State:   state,
		})
	}
	sort.Slice(eps, func(i, j int) bool { return eps[i].AirsAt < eps[j].AirsAt })

	writeJSON(w, map[string]any{
		"from":     from.Format(time.RFC3339),
		"to":       to.Format(time.RFC3339),
		"count":    len(eps),
		"episodes": eps,
	})
}

// handleStats summarises episode state for a homepage widget.
func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	shows, err := s.st.ListShows()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	type perShow struct {
		Name        string `json:"name"`
		Next        int    `json:"next"`
		Downloading int    `json:"downloading"`
		Downloaded  int    `json:"downloaded"`
		Watched     int    `json:"watched"`
		Deleted     int    `json:"deleted"`
	}
	out := struct {
		Shows       int       `json:"shows"`
		Downloading int       `json:"downloading"`
		Downloaded  int       `json:"downloaded"`
		Watched     int       `json:"watched"`
		Deleted     int       `json:"deleted"`
		PerShow     []perShow `json:"per_show"`
	}{PerShow: []perShow{}}

	out.Shows = len(shows)

	for _, sh := range shows {
		eps, err := s.st.EpisodesForShow(sh.ID)
		if err != nil {
			continue
		}
		p := perShow{Name: sh.CanonicalName, Next: s.st.NextUnwatched(sh.ID)}
		for _, ep := range eps {
			switch episode.ParseState(string(ep.State)) {
			case episode.Downloading:
				out.Downloading++
				p.Downloading++
			case episode.Downloaded:
				out.Downloaded++
				p.Downloaded++
			case episode.Watched:
				out.Watched++
				p.Watched++
			case episode.Deleted:
				out.Deleted++
				p.Deleted++
			}
		}
		out.PerShow = append(out.PerShow, p)
	}
	writeJSON(w, out)
}

// handleDebugToggle switches verbose logging on or off at runtime.
func (s *Server) handleDebugToggle(w http.ResponseWriter, r *http.Request) {
	var req struct {
		On bool `json:"on"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	debug.Set(req.On)
	log.Printf("debug mode: %v", req.On)
	writeJSON(w, map[string]any{"debug": req.On})
}
func (s *Server) handleDebug(w http.ResponseWriter, r *http.Request) {
	shows, err := s.st.ListShows()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	now := time.Now()

	type epInfo struct {
		Number int    `json:"number"`
		State  string `json:"state"`
		Path   string `json:"path"`
	}
	type showInfo struct {
		Name       string   `json:"name"`
		NextEp     int      `json:"next_ep"`
		NextAirsAt *string  `json:"next_airs_at"`
		Trained    bool     `json:"trained"`
		Due        bool     `json:"due"`
		Interval   string   `json:"poll_interval"`
		Episodes   []epInfo `json:"episodes"`
	}

	out := make([]showInfo, 0, len(shows))
	for _, sh := range shows {
		si := showInfo{Name: sh.CanonicalName, NextEp: s.st.NextUnwatched(sh.ID)}
		// The air line is the site's countdown, verbatim: a true fact about
		// the season. NextEp above is the user's progress — the two can
		// legitimately differ, and both are honest.
		if n, at, _ := s.st.SiteNextEpisode(sh.ID); at != nil && n > 0 {
			si.NextEp = n
			formatted := at.Format(time.RFC3339)
			si.NextAirsAt = &formatted
		}
		offsets, _ := s.st.GroupOffsets(sh.ID)
		si.Trained = len(offsets) > 0

		eps, err := s.st.EpisodesForShow(sh.ID)
		if err == nil {
			anchorEp, anchor, _ := s.st.NextEpisode(sh.ID)
			var states []cycle.State
			for _, ep := range eps {
				states = append(states, cycle.StateOf(ep, anchorEp, anchor, now))
				ei := epInfo{Number: ep.Number, State: string(ep.State), Path: ep.FilePath}
				si.Episodes = append(si.Episodes, ei)
			}
			if d, ok := cycle.PollInterval(states); ok {
				si.Due = true
				si.Interval = d.String()
			}
		}
		out = append(out, si)
	}

	writeJSON(w, map[string]any{
		"debug":  debug.Enabled(),
		"now":    now.Format(time.RFC3339),
		"window": cycle.Window.String(),
		"shows":  out,
		"hint":   "POST /api/debug {\"on\":true} to switch verbose logging on",
	})
}

// handleWatched records a watch signal from a player script or the UI.
//
// The filename is matched server-side: the PC sends the raw path, and the
// server — which holds the aliases, the per-group offsets and the confidence
// model — decides which show and episode it was. A client-side parse would
// duplicate all of that and drift.
//
// Uncertainty refuses: if the file does not match a tracked show, or the
// episode is ambiguous, nothing is marked. Failure never deletes.
func (s *Server) handleWatched(w http.ResponseWriter, r *http.Request) {
	var req struct {
		// Path is the full file path as the player saw it. Only the base name is used
		// for matching, so the player's directory layout does not matter.
		Path string `json:"path"`
		// ShowID and Episode are the manual path from the UI. When both are
		// set they take precedence over matching the path.
		ShowID  int64 `json:"show_id"`
		Episode int   `json:"episode"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}

	var showID int64
	var epNum int
	var source string

	if req.ShowID != 0 && req.Episode != 0 {
		// Manual marking: the user said so, no matching needed.
		sh, err := s.st.GetShow(req.ShowID)
		if err != nil || sh == nil {
			writeErr(w, http.StatusNotFound, fmt.Errorf("show %d not found", req.ShowID))
			return
		}
		showID, epNum = sh.ID, req.Episode
		source = "manual"
	} else {
		// Player path: match the filename against tracked shows.
		base := baseName(req.Path)
		matched, ep, err := s.matchFile(base)
		if err != nil {
			writeErr(w, http.StatusUnprocessableEntity, err)
			return
		}
		showID, epNum = matched, ep
		source = "player"
	}

	if err := s.recordWatched(showID, epNum, source); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}

	writeJSON(w, map[string]any{
		"show_id": showID, "episode": epNum, "source": source,
	})
}

// handleWatchedVerify reports whether an episode is marked watched, without
// changing anything.
//
// A player script uses this to settle a watch signal whose outcome it could
// not observe: the request may have reached the server even though the
// response never came back. Reading the state answers definitively, so the
// client can drop a signal that landed and retry only one that did not.
//
// Matching is the same as /api/watched, so a path that can be marked is
// also a path that can be verified.
func (s *Server) handleWatchedVerify(w http.ResponseWriter, r *http.Request) {
	var req struct {
		// Path is the full file path as the player saw it. Only the base name
		// is used for matching, so the player's directory layout does not
		// matter.
		Path string `json:"path"`
		// ShowID and Episode address an episode directly, for a caller that
		// already knows which one it means.
		ShowID  int64 `json:"show_id"`
		Episode int   `json:"episode"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}

	var showID int64
	var epNum int

	if req.ShowID != 0 && req.Episode != 0 {
		showID, epNum = req.ShowID, req.Episode
	} else {
		base := baseName(req.Path)
		matched, ep, err := s.matchFile(base)
		if err != nil {
			writeErr(w, http.StatusUnprocessableEntity, err)
			return
		}
		showID, epNum = matched, ep
	}

	ep, err := s.st.GetEpisode(showID, epNum)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if ep == nil {
		writeErr(w, http.StatusNotFound, fmt.Errorf("show %d episode %d not found", showID, epNum))
		return
	}

	writeJSON(w, map[string]any{
		"show_id": showID, "episode": epNum, "state": string(ep.State),
		"watched": ep.State == episode.Watched,
	})
}

// baseName extracts the filename from a path that may come from any OS.
//
// filepath.Base is not enough: the server runs on Linux, and a player on the
// user's machine may send Windows paths whose separator is backslash.
// Splitting on both separators keeps the matching independent of where the
// player ran.
func baseName(path string) string {
	if i := strings.LastIndexAny(path, `/\`); i >= 0 {
		return path[i+1:]
	}
	return path
}

// matchFile resolves a filename to the episode kishizu downloaded.
//
// The lookup is exact: kishizu named the file when the download completed
// and stored the path, so a name matching a stored episode is the answer.
// There is nothing to infer — a filename kishizu does not recognise is not
// an episode kishizu owns. Guessing one from the name mis-attributes watches:
// a franchise sibling's aliases score above threshold, and a library-shaped
// name reads as provenance it does not carry.
func (s *Server) matchFile(base string) (int64, int, error) {
	ep, err := s.st.FindByFileName(base)
	if err != nil {
		return 0, 0, err
	}
	if ep == nil {
		return 0, 0, fmt.Errorf("no downloaded episode named %q", base)
	}
	return ep.ShowID, ep.Number, nil
}

// SetTimetable attaches the seasonal timetable cache, which backs the browse
// list. Without it the browse endpoints report that browsing is unavailable
// rather than returning an empty list that looks like "nothing is airing".
func (s *Server) SetTimetable(c *schedule.Cache) { s.timetable = c }

// ListenAndServe starts the server and blocks until ctx is cancelled.
//
// Timeouts are set explicitly: without them a slow or stuck client holds a
// connection open indefinitely, and the goroutine with it.
func (s *Server) ListenAndServe(ctx context.Context, addr string) error {
	srv := &http.Server{
		Addr: addr,
		// Refuse actions sent by other websites open in the user's browser.
		// Players, scripts and media servers are not browsers and pass.
		Handler:           http.NewCrossOriginProtection().Handler(s.Handler()),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()
	log.Printf("kishizu %s listening on %s", version.String(), addr)
	err := srv.ListenAndServe()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// ---------- pages ----------

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if err := s.tmpl.ExecuteTemplate(w, "index.html", nil); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

// ---------- shows ----------

// handleAddShow creates a show from the UI.
//
// The only accepted input is an animeschedule.net URL. The browse modal builds
// the show's page URL from its slug and sends the same shape, so both paths
// are one machinery: the slug is what carries the schedule identity —
// matching, the air-date anchor and the season length all come from the show's
// page. Pasting the URL is the manual path; Browse is the easy one.
//
// The show's NAME comes from the fetched page — the URL itself is never
// stored as a name. The canonical name is stored as an alias of itself, so
// matching needs no special case.
//
// Aliases are accepted in the request body but ignored: the schedule page
// is the alias source, and it fills in every alternative name on add. The
// field is kept so an old cached page or script that still sends it gets
// the same response instead of a decode error.
//
// Start carries the mid-season backfill choice. Empty (or "first") is the
// default and backfills from episode 1; "next" starts at the episode that
// next airs, ignoring the already-released backlog. The choice only bites for
// a show with episodes already out — for anything else both values are the
// same. See createShowFromSlug and store.SetStartEpisode.
func (s *Server) handleAddShow(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name    string   `json:"name"`
		Aliases []string `json:"aliases"` // parse-and-ignore; see doc comment
		Start   string   `json:"start"`   // "" | "first" | "next"; see doc comment
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("name is required"))
		return
	}
	startNext, err := parseStart(req.Start)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}

	// The URL is the identity-bearing input. Resolve it first so the show is
	// created under its real title, and so enrichment fills in the art and
	// aliases for the user.
	slug := schedule.SlugFromURL(req.Name)
	if slug == "" {
		writeErr(w, http.StatusBadRequest, fmt.Errorf(
			"add shows by pasting an animeschedule.net URL, or from the browse list — a plain name has no schedule identity, so there is no anchor to hunt from"))
		return
	}
	// Adding a show twice is a success that changes nothing. The Add button on
	// a sequel alert is retried when its first answer got lost on the way to
	// the phone, and a failure here would leave it stuck on screen for good.
	if have, err := s.st.ShowBySlug(slug); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	} else if have != nil {
		writeJSON(w, map[string]any{
			"id": have.ID, "name": have.CanonicalName, "slug": have.Slug, "start_ep": have.StartEp,
			"already": true,
		})
		return
	}
	sh, err := s.createShowFromSlug(slug, startNext)
	if err != nil {
		// A 404 from the schedule is the user's typo: the site is up and says
		// this slug is a show. That is a bad request, and the message should
		// say what to do next — check the spelling, or find the show in the
		// browse list. A transport failure is different: nothing was
		// established, so it stays a 502.
		if errors.Is(err, schedule.ErrNotFound) {
			writeErr(w, http.StatusBadRequest, fmt.Errorf(
				"no show at %q — check the spelling, or find it in Browse this season", req.Name))
			return
		}
		writeErr(w, http.StatusBadGateway, fmt.Errorf("could not read that show's page: %v", err))
		return
	}
	log.Printf("add-show: %s (id %d, %d aliases, slug %q, start ep %d)",
		sh.CanonicalName, sh.ID, len(sh.Aliases), sh.Slug, sh.StartEp)
	writeJSON(w, map[string]any{
		"id": sh.ID, "name": sh.CanonicalName, "slug": sh.Slug, "start_ep": sh.StartEp,
	})
}

// parseStart reads the backfill choice. Only two values are meaningful; a
// typo is a bad request rather than a silent default, so a client that meant
// "skip the backlog" never gets the whole season downloaded instead.
func parseStart(v string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "first":
		return false, nil
	case "next":
		return true, nil
	default:
		return false, fmt.Errorf(`start must be "first" or "next"`)
	}
}

// handlePreviewShow resolves a show's page and reports what it says, without
// creating anything. The UI uses it to decide whether adding a mid-season show
// warrants the backfill choice: a show with episodes already out
// (next_episode > 1) is offered "start from 1" or "start from the next one".
//
// Read-only and best-effort-by-contract: the UI treats a failure here as "no
// choice to offer" and falls back to the plain add, which surfaces the real
// error in the same place.
func (s *Server) handlePreviewShow(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("name is required"))
		return
	}
	slug := schedule.SlugFromURL(req.Name)
	if slug == "" {
		writeErr(w, http.StatusBadRequest, fmt.Errorf(
			"add shows by pasting an animeschedule.net URL, or from the browse list — a plain name has no schedule identity, so there is no anchor to hunt from"))
		return
	}
	info, err := schedule.FetchShowResilient(nil, slug)
	if err != nil {
		if errors.Is(err, schedule.ErrNotFound) {
			writeErr(w, http.StatusBadRequest, fmt.Errorf(
				"no show at %q — check the spelling, or find it in Browse this season", req.Name))
			return
		}
		writeErr(w, http.StatusBadGateway, fmt.Errorf("could not read that show's page: %v", err))
		return
	}
	writeJSON(w, map[string]any{
		"name":         info.Title,
		"slug":         slug,
		"image_url":    info.ImageURL,
		"next_episode": info.LatestEpisode,
		"episodes":     info.Episodes,
		"status":       info.Status,
	})
}

// createShowFromSlug adds a show by its animeschedule identity. The page's
// own title becomes the canonical name; the slug is recorded so the daily
// refresh matches exactly; enrichment fills in aliases and art. Best-effort
// throughout — a partial record is still a usable show.
//
// The timetable cache is the fast path for shows on the current season's
// list, but its tile air time is not the anchor — the anchor comes from the
// show's own page. So the cache-hit path also fetches the page in the
// background: a show added from browse gets a real anchor immediately
// instead of waiting up to a day for the daily refresh.
//
// startNext is the mid-season backfill choice. When set, the show's floor is
// pinned to the page's next episode (see store.SetStartEpisode), so the
// already-aired backlog is never hunted. The floor needs the page's countdown,
// which the cache does not carry, so a "next" add always takes the page path
// even for a show on the current season's list.
func (s *Server) createShowFromSlug(slug string, startNext bool) (*store.Show, error) {
	// The cache is the fast path: the browse list already holds the title, the
	// English name and the art, so adding from browse costs no network I/O and
	// works when animeschedule is unreachable. It is skipped for a "next" add,
	// which needs the countdown the cache does not carry.
	if !startNext {
		if e := s.lookupTimetable(slug); e != nil {
			name := e.Title
			if name == "" {
				name = slug
			}
			sh, err := s.st.CreateShow(name, nil)
			if err != nil {
				return nil, err
			}
			if err := s.st.SetSlug(sh.ID, slug); err != nil {
				log.Printf("add-show: set slug %s: %v", slug, err)
			} else {
				sh.Slug = slug
			}
			s.applyTimetableEntry(sh, e)
			// The tile's air time is not the anchor, and the daily refresh is up
			// to a day away. Fetch the page now so the show's hunt window starts
			// from the real countdown. Best-effort: the show exists either way,
			// and the refresh will fill it in tomorrow.
			go s.enrichFromSchedule(sh)
			return sh, nil
		}
	}

	// Not on this season's list. That is not an error on its own — the cache
	// only covers the current cour, and a show can be added by URL from any
	// season — so fall back to the page.
	info, err := schedule.FetchShowResilient(nil, slug)
	if err != nil {
		// A 404 proves the slug is a show; anything else is the absence of
		// evidence. Only the first is worth reporting as a finding.
		if errors.Is(err, schedule.ErrNotFound) {
			return nil, fmt.Errorf("no show at that URL: %w", err)
		}
		return nil, fmt.Errorf("could not read that show's page: %w", err)
	}
	name := info.Title
	if name == "" {
		name = slug
	}
	sh, err := s.st.CreateShow(name, nil)
	if err != nil {
		return nil, err
	}
	if err := s.st.SetSlug(sh.ID, slug); err != nil {
		log.Printf("add-show: set slug %s: %v", slug, err)
	} else {
		sh.Slug = slug
	}
	// Pin the floor before enrichment writes the anchor, so the anchor
	// materialises at the floor rather than at episode 1.
	if startNext && info.LatestEpisode > 1 {
		if err := s.st.SetStartEpisode(sh.ID, info.LatestEpisode); err != nil {
			log.Printf("add-show: set start ep %s: %v", slug, err)
		} else {
			sh.StartEp = info.LatestEpisode
		}
	}
	s.enrichFromSchedule(sh)
	return sh, nil
}

// lookupTimetable finds a slug in the cached season list. Nil when browsing is
// not configured, or the cache has not been populated yet.
func (s *Server) lookupTimetable(slug string) *schedule.Entry {
	if s.timetable == nil {
		return nil
	}
	tt, err := s.timetable.Get()
	if err != nil || tt == nil {
		return nil
	}
	return tt.Lookup(slug)
}

// applyTimetableEntry fills a new show in from its cached timetable entry.
//
// The cache carries the same fields the show page does, so this is the
// offline equivalent of enrichFromSchedule.
func (s *Server) applyTimetableEntry(sh *store.Show, e *schedule.Entry) {
	if e.EnglishTitle != "" {
		if err := s.st.AddAliasFrom(sh.ID, e.EnglishTitle, "schedule"); err != nil {
			log.Printf("add-show: add english alias %s: %v", e.Slug, err)
		}
	}
	if e.ImageURL != "" {
		if err := s.st.SetImageURL(sh.ID, e.ImageURL); err != nil {
			log.Printf("add-show: set image %s: %v", e.Slug, err)
		} else {
			sh.ImageURL = e.ImageURL
		}
	}
}

// enrichFromSchedule fills a show in from its animeschedule page: every
// alternative name, the airing status and the cover art.
//
// Best-effort throughout. A failure here leaves the show exactly as the user
// typed it, which is still a usable show — the schedule is an enrichment, never
// a dependency. That is the same posture the daily refresh takes.
func (s *Server) enrichFromSchedule(sh *store.Show) {
	if sh.Slug == "" {
		return
	}
	info, err := schedule.FetchShowResilient(nil, sh.Slug)
	if err != nil {
		log.Printf("schedule: fetch %s: %v", sh.Slug, err)
		return
	}

	// The page's Status is the season-complete signal, recorded verbatim so
	// the listener can read it rather than inferring from a missing countdown.
	if err := s.st.SetAiringStatus(sh.ID, info.Status); err != nil {
		log.Printf("schedule: set status %s: %v", sh.Slug, err)
	} else {
		sh.AiringStatus = info.Status
	}

	// Alternative names, tagged with their provenance. Abbreviations are
	// stored too but marked separately: too short to match on, still useful as
	// a Nyaa feed query.
	for _, a := range info.Aliases() {
		if err := s.st.AddAliasFrom(sh.ID, a, "schedule"); err != nil {
			log.Printf("schedule: add alias %q: %v", a, err)
		}
	}

	// The page's countdown is the anchor when it has one: LatestEpisode and
	// NextAirsAt are exactly the fact the daily refresh writes, so a
	// show added mid-season starts with a correct anchor instead of waiting
	// up to 24h. The Release Time (episode 1's slot) is the fallback for a
	// show that has not premiered — the only air information that exists.
	if !info.NextAirsAt.IsZero() && info.LatestEpisode > 0 {
		if err := s.st.SetNextEpisode(sh.ID, info.LatestEpisode, info.NextAirsAt); err != nil {
			log.Printf("schedule: set anchor %s: %v", sh.Slug, err)
		}
	} else if !info.AirsAt.IsZero() {
		if err := s.st.SetNextEpisode(sh.ID, 1, info.AirsAt); err != nil {
			log.Printf("schedule: set air time %s: %v", sh.Slug, err)
		}
	}

	if info.ImageURL != "" {
		if err := s.st.SetImageURL(sh.ID, info.ImageURL); err != nil {
			log.Printf("schedule: set image %s: %v", sh.Slug, err)
		} else {
			sh.ImageURL = info.ImageURL
			if s.art != nil {
				if _, err := s.art.Ensure(info.ImageURL); err != nil {
					log.Printf("art: cache %s: %v", sh.CanonicalName, err)
				}
			}
		}
	}

	// Reload so the response carries the aliases we just added.
	if fresh, err := s.st.GetShow(sh.ID); err == nil && fresh != nil {
		*sh = *fresh
	}
	log.Printf("schedule: enriched %s (%d aliases)",
		sh.CanonicalName, len(sh.Aliases))
}

// handleDeleteShow removes a show and everything learned about it.
//
// Deleting is the only way to drop a season once it has finished, and the
// only undo for one added by mistake. By default it leaves files on disk —
// removing a show stops kishizu tracking it. The caller may ask for the
// episodes to be deleted too; that is best effort and never blocks the
// removal, because leaving a show monitored because one file would not
// delete is worse than leaving an orphan behind.
func (s *Server) handleDeleteShow(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID          int64 `json:"id"`
		DeleteFiles bool  `json:"delete_files"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	sh, err := s.st.GetShow(req.ID)
	if err != nil || sh == nil {
		writeErr(w, http.StatusNotFound, fmt.Errorf("show %d not found", req.ID))
		return
	}

	var (
		filesDeleted int
		filesFailed  []string
		fileErr      error
	)
	if req.DeleteFiles {
		if s.watch == nil || s.watch.Library == "" {
			writeErr(w, http.StatusBadRequest,
				errors.New("deleting files is not configured: set server.library"))
			return
		}
		filesDeleted, filesFailed, fileErr = s.watch.DeleteShowFiles(sh.ID)
	}

	if err := s.st.DeleteShow(sh.ID); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	log.Printf("delete-show: %s", sh.CanonicalName)

	resp := map[string]any{
		"deleted":       sh.CanonicalName,
		"files_deleted": filesDeleted,
	}
	if len(filesFailed) > 0 {
		resp["files_failed"] = len(filesFailed)
		resp["warning"] = fmt.Sprintf("%d file(s) could not be deleted", len(filesFailed))
		log.Printf("delete-show: %s: %d file(s) could not be deleted: %s",
			sh.CanonicalName, len(filesFailed), strings.Join(filesFailed, "; "))
	}
	if fileErr != nil {
		resp["warning"] = "files could not be deleted: " + fileErr.Error()
		log.Printf("delete-show: %s: delete files: %v", sh.CanonicalName, fileErr)
	}
	writeJSON(w, resp)
}

type showJSON struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	// Display is the name to show: the stored name cleaned of the schedule
	// site's page suffix and its "(English)" half. Name stays the identity.
	Display string `json:"display"`
	// PageURL is the show's animeschedule page. Empty for a show without one.
	PageURL string `json:"page_url,omitempty"`
	// NotFound is true when the show is airing and the last search, across
	// all of its names, found no release of it.
	NotFound bool `json:"not_found"`
	Next     int  `json:"next"`
	// Regrab is the episode the Re-grab button acts on: the one the card's
	// status is about, which is not always the next to watch.
	Regrab  int            `json:"regrab"`
	Aliases []string       `json:"aliases"`
	Offsets map[string]int `json:"offsets"`
	Trained bool           `json:"trained"`
	// Adopted is true for a finished season taken from releases.moe. Such a
	// show is never trained and never polled, so the UI suppresses both
	// controls: training does not apply to it.
	Adopted bool `json:"adopted"`
	// Finished is true when the season is complete: the schedule says it has
	// ended and every released episode has a download. The UI files such a
	// show under Complete. A finished season still owed an episode is not
	// complete, and stays under Airing while it is hunted.
	Finished bool `json:"finished"`
	// ImageURL is the season's cover art from the schedule, empty when unknown.
	ImageURL string `json:"image_url"`
	// NextSchedule is the show's anchor: the next unaired episode and its
	// air time, exactly as the schedule's countdown publishes it.
	NextSchedule *scheduleJSON `json:"next_schedule"`
	// State is the user-facing cycle state of the show's next episode.
	State string `json:"state"`
	// NeedsAttention is true when the state requires user action: no air date,
	// or a window that closed empty.
	NeedsAttention bool `json:"needs_attention"`
	// Counts for the stats display.
	Downloaded int `json:"downloaded"`
	Watched    int `json:"watched"`
	Deleted    int `json:"deleted"`
	// Files is how many episode files removing the show could delete. Zero
	// when file deletion is not configured, so the UI never offers a control
	// that cannot work.
	Files int `json:"files"`
}

type scheduleJSON struct {
	Episode int    `json:"episode"`
	AirsAt  string `json:"airs_at"`
	// Status is the derived state: "aired" when the time has passed and no
	// download has confirmed it, otherwise "upcoming".
	Status string `json:"status"`
}

func (s *Server) handleListShows(w http.ResponseWriter, r *http.Request) {
	shows, err := s.st.ListShows()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}

	// File deletion needs both a handler and a library root. When either is
	// missing, the count stays zero and the UI hides the option rather than
	// offering a control that would fail.
	canDeleteFiles := s.watch != nil && s.watch.Library != ""

	out := make([]showJSON, 0, len(shows))
	for _, sh := range shows {
		next := s.st.NextUnwatched(sh.ID)
		offsets, _ := s.st.GroupOffsets(sh.ID)
		j := showJSON{
			ID:       sh.ID,
			Name:     sh.CanonicalName,
			Next:     next,
			Aliases:  sh.Aliases,
			Offsets:  offsets,
			Trained:  len(offsets) > 0,
			Adopted:  sh.Source == store.SourceSeaDex,
			Finished: sh.Finished() && !s.st.Owed(sh.ID, time.Now()),
			ImageURL: s.imageFor(sh),
			Display:  displayName(sh.CanonicalName),
		}
		if sh.Slug != "" {
			j.PageURL = schedule.ShowURL(sh.Slug)
		}
		if e := s.st.JournalEntryFor(sh.ID, "show", store.JournalFound); e != nil && e.Outcome == "none" {
			j.NotFound = true
		}
		// The air line renders the site's countdown verbatim: it is a fact
		// about the season regardless of where kishizu's work is. The card's
		// state comes from the watch-gated anchor, which can sit episodes
		// behind — two independent numbers rather than one reconciled one.
		siteEp, siteAt, err := s.st.SiteNextEpisode(sh.ID)
		if err != nil {
			siteEp, siteAt = 0, nil
		}
		anchorEp, anchorAt, err := s.st.NextEpisode(sh.ID)
		if err != nil {
			anchorEp, anchorAt = 0, nil
		}
		if eps, err := s.st.EpisodesForShow(sh.ID); err == nil {
			var states []cycle.State
			for _, ep := range eps {
				states = append(states, cycle.StateOf(ep, anchorEp, anchorAt, time.Now()))
				if canDeleteFiles && ep.FilePath != "" {
					j.Files++
				}
				switch episode.ParseState(string(ep.State)) {
				case episode.Downloaded:
					j.Downloaded++
				case episode.Watched:
					j.Watched++
				case episode.Deleted:
					j.Deleted++
				}
			}
			// Aired means episode 1 has happened. Any one of three proofs
			// settles it: an episode row past wanted (direct evidence), the
			// site's countdown pointing past ep1 (the site advances the cursor
			// only because the premiere aired), or the effective anchor being
			// ep1 with its air time passed. An unknown site cursor settles
			// nothing: the site lists announced-but-unscheduled shows, and an
			// announced show has not premiered.
			aired := j.Downloaded > 0 || j.Watched > 0 || j.Deleted > 0 ||
				siteEp > 1 ||
				(anchorEp == 1 && anchorAt != nil && !anchorAt.After(time.Now()))
			// Complete needs both halves: the schedule says no more are
			// coming, and every released episode has a download.
			done := sh.Finished() && !s.st.Owed(sh.ID, time.Now())
			j.Regrab = next
			j.State, j.NeedsAttention = showState(states, j.Trained, aired, sh.Source == store.SourceSeaDex, done)
			for i, st := range states {
				if (st == cycle.Missing || st == cycle.Downloading) && string(st) == j.State {
					j.Regrab = eps[i].Number
					break
				}
			}
		}
		// A 0 site cursor is corruption rather than a schedule (see the aired
		// calculation above): serving it would render an "Ep 0" line for a
		// premiere the site lists without a date.
		if siteAt != nil && siteEp >= 1 {
			status := "upcoming"
			if siteAt.Before(time.Now()) {
				status = "aired"
			}
			j.NextSchedule = &scheduleJSON{
				Episode: siteEp,
				AirsAt:  siteAt.Format(time.RFC3339),
				Status:  status,
			}
		}
		out = append(out, j)
	}
	writeJSON(w, out)
}

// displayName is the first clean name inside a stored one.
func displayName(stored string) string {
	if c := names.Clean(stored); len(c) > 0 {
		return c[0]
	}
	return stored
}

// imageFor resolves a show's cover art to a locally cached file when the
// cache has it, so the browser never reaches the schedule's CDN. Falls back
// to the remote URL when the art is not cached yet.
func (s *Server) imageFor(sh *store.Show) string {
	if sh.ImageURL == "" || s.art == nil {
		return sh.ImageURL
	}
	name, err := s.art.Ensure(sh.ImageURL)
	if err != nil || name == "" {
		return sh.ImageURL
	}
	return "/art/" + name
}

// NeedsTraining is the state of a show that has never been trained.
//
// It is a show-level state rather than a cycle state: the cycle is about
// episodes. It is surfaced in the same field because the card has one status
// line, and an untrained show is inert — nothing will ever be downloaded for
// it until it is trained.
const NeedsTraining = "needs training"

// Upcoming is the state of a show whose first episode has not aired yet.
//
// Training is impossible before there is anything to train on — there are no
// releases for an episode that does not exist. An unaired show is simply
// waiting. The air time may also be unknown (the site lists
// announced-but-unscheduled shows), so the card reads "upcoming" without a
// date.
const Upcoming = "upcoming"

// Complete is the state of a season adopted from SeaDex: finished, on disk or
// on its way, and never hunted.
//
// It gets its own section: an adopted season has no air dates and no
// training, so the airing questions (has it aired, is it trained) do not
// apply, and the card would otherwise present kishizu as watching it week by
// week.
const Complete = "complete"

// The most demanding episode wins: hunting beats ready-to-watch beats
// up-to-date. Any no-release-found episode sets NeedsAttention, since that is
// the state asking the user to look at it.
//
// trained is passed in rather than derived here because it is a property of the
// show, not of any episode, and the caller already has it. aired reports
// whether episode 1 has happened yet; until it has, there is nothing to train
// on and nothing to hunt for.
// adopted reports that the show came from a finished-season adoption
// rather than the airing schedule. Such a show has no air dates and is never
// trained, so the usual "has it aired yet" and "is it trained" questions do
// not apply: it is already on disk or on its way.
// finished reports that the schedule's Status field says the season has
// ended AND every released episode has a download. Only then is there
// nothing left to hunt, so it reads as complete.
func showState(states []cycle.State, trained, aired, adopted, finished bool) (string, bool) {
	attention := false
	for _, s := range states {
		if s == cycle.NoReleaseFound {
			attention = true
		}
	}
	// Nothing to train on until the first episode exists: a show premiering
	// in four months has no releases to train against yet.
	// An adopted season has no air dates and is never trained, so the airing
	// gates do not apply: the release was chosen by hand and is already in
	// flight or on disk.
	if adopted {
		for _, s := range states {
			if s == cycle.Missing {
				return string(cycle.Missing), true
			}
		}
		for _, s := range states {
			if s == cycle.Downloading {
				return string(cycle.Downloading), false
			}
		}
		for _, s := range states {
			if s == cycle.ReadyToWatch {
				return string(cycle.ReadyToWatch), false
			}
		}
		// Nothing outstanding: the season is on disk and watched, or was
		// adopted and has already been consumed. Either way it is complete:
		// there is no next episode coming.
		return Complete, false
	}

	if !aired {
		return Upcoming, false
	}
	// The schedule says the season has ended. Outstanding episodes still
	// matter — a missing file needs a decision — but once nothing is in
	// flight the season reads as complete: there is no next episode coming.
	if finished {
		for _, s := range states {
			if s == cycle.Missing {
				return string(cycle.Missing), true
			}
		}
		for _, s := range states {
			if s == cycle.Downloading {
				return string(cycle.Downloading), false
			}
		}
		for _, s := range states {
			if s == cycle.ReadyToWatch {
				return string(cycle.ReadyToWatch), false
			}
		}
		return Complete, false
	}
	// An untrained show cannot match a release, so nothing else on the card
	// means anything yet.
	if !trained {
		return NeedsTraining, true
	}
	// A missing file is the most urgent thing on the card: it needs a decision
	// (re-grab or mark watched) before anything else makes sense.
	for _, s := range states {
		if s == cycle.Missing {
			return string(cycle.Missing), true
		}
	}
	// Downloading outranks hunting: the episode is already in flight, and the
	// card must not present the listener as still looking for it.
	for _, s := range states {
		if s == cycle.Downloading {
			return string(cycle.Downloading), attention
		}
	}
	for _, s := range states {
		if s == cycle.Hunting {
			return string(cycle.Hunting), attention
		}
	}
	for _, s := range states {
		if s == cycle.ReadyToWatch {
			return string(cycle.ReadyToWatch), attention
		}
	}
	return string(cycle.UpToDate), attention
}
