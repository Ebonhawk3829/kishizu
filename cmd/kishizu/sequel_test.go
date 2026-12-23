package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Ebonhawk3829/kishizu/internal/episode"
	"github.com/Ebonhawk3829/kishizu/internal/notify"
	"github.com/Ebonhawk3829/kishizu/internal/schedule"
	"github.com/Ebonhawk3829/kishizu/internal/store"
	"github.com/Ebonhawk3829/kishizu/internal/web"
)

// sequelRig is a finished show with a sequel listed, a stand-in ntfy that
// records what it was sent, and a running kishizu for the button to call.
type sequelRig struct {
	st     *store.Store
	sh     *store.Show
	a      sequelAlerter
	sent   []http.Header
	bodies []string
	fail   bool // ntfy refuses messages while true
	site   map[string]string
}

func page(title, status, extra string) string {
	return fmt.Sprintf(`<html><head><title>%s | AnimeSchedule</title></head><body>
<div class="information-content-wrapper"><h3>Status</h3><div>%s</div></div>%s</body></html>`, title, status, extra)
}

const akaneSequelTile = `<a href="/anime/akane-banashi-2nd-season" class="relation-tile">
<div class="relation-text sequels-text">Sequel</div>
<span class="related-anime-title">Akane-banashi 2nd Season</span></a>`

func newSequelRig(t *testing.T) *sequelRig {
	t.Helper()
	r := &sequelRig{site: map[string]string{
		"/anime/akane-banashi": page("Akane-banashi", "Finished", akaneSequelTile),
		"/anime/akane-banashi-2nd-season": page("Akane-banashi 2nd Season", "Upcoming",
			`<time id="release-time-raw" datetime="2099-01-10T12:00:00Z"></time>`),
	}}

	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	r.st = st

	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		p, ok := r.site[req.URL.Path]
		if !ok {
			http.Error(w, "down", http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(p))
	}))
	t.Cleanup(site.Close)
	t.Cleanup(schedule.PinShowURL(site.URL))

	ntfy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if r.fail {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		b, _ := io.ReadAll(req.Body)
		r.sent = append(r.sent, req.Header.Clone())
		r.bodies = append(r.bodies, string(b))
	}))
	t.Cleanup(ntfy.Close)

	srv, err := web.New(st)
	if err != nil {
		t.Fatal(err)
	}
	app := httptest.NewServer(srv.Handler())
	t.Cleanup(app.Close)

	r.a = sequelAlerter{st: st, n: notify.NewNtfy(ntfy.URL + "/kishizu"), publicURL: app.URL + "/"}

	r.sh, err = st.CreateShow("Akane-banashi", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetSlug(r.sh.ID, "akane-banashi"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetNextEpisode(r.sh.ID, 2, time.Now().Add(-6*time.Hour)); err != nil {
		t.Fatal(err)
	}
	for ep := 1; ep <= 2; ep++ {
		if err := st.UpsertEpisode(r.sh.ID, ep, episode.Downloading, "h", "t"); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

// read is one read of the finished show's page, by the path a watch signal
// takes.
func (r *sequelRig) read() { refreshShow(r.st, nil, r.a, r.sh.ID) }

// TestSequelAlertAddsTheShow follows the alert end to end: a completed season
// sends one message, and doing exactly what its button says adds the sequel.
func TestSequelAlertAddsTheShow(t *testing.T) {
	r := newSequelRig(t)
	r.read()
	r.read() // a later check must not repeat it

	if len(r.sent) != 1 {
		t.Fatalf("sent %d messages, want 1", len(r.sent))
	}
	if got := r.sent[0].Get("Title"); got != "Sequel listed: Akane-banashi 2nd Season" {
		t.Errorf("title = %q", got)
	}
	if want := "Akane-banashi is complete. The sequel airs " +
		time.Date(2099, 1, 10, 12, 0, 0, 0, time.UTC).Local().Format("2 Jan 2006") + "."; r.bodies[0] != want {
		t.Errorf("body = %q, want %q", r.bodies[0], want)
	}
	if got := r.sent[0].Get("Click"); got != schedule.ShowURL("akane-banashi-2nd-season") {
		t.Errorf("click = %q, want the sequel's page", got)
	}

	var actions []struct {
		Action, Label, URL, Method, Body string
		Clear                            bool
	}
	if err := json.Unmarshal([]byte(r.sent[0].Get("Actions")), &actions); err != nil || len(actions) != 1 {
		t.Fatalf("actions = %q: %v", r.sent[0].Get("Actions"), err)
	}
	a := actions[0]
	if a.Action != "http" || a.Label != "Add to Kishizu" || a.Method != "POST" || !a.Clear {
		t.Errorf("action = %+v", a)
	}

	// Tapped twice: the second is a success too, and adds nothing.
	for i := 1; i <= 2; i++ {
		resp, err := http.Post(a.URL, "application/json", strings.NewReader(a.Body))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("tap %d: status = %d, want 200", i, resp.StatusCode)
		}
	}
	shows, _ := r.st.ListShows()
	if len(shows) != 2 {
		t.Fatalf("%d shows, want the season and its sequel", len(shows))
	}
	if have, _ := r.st.ShowBySlug("akane-banashi-2nd-season"); have == nil {
		t.Error("the sequel was not added")
	}
}

// TestSequelAlertStaysQuiet covers the cases that must not ping.
func TestSequelAlertStaysQuiet(t *testing.T) {
	cases := map[string]func(t *testing.T, r *sequelRig){
		"still airing": func(t *testing.T, r *sequelRig) {
			r.site["/anime/akane-banashi"] = page("Akane-banashi", "Ongoing", akaneSequelTile)
		},
		"an episode is still owed": func(t *testing.T, r *sequelRig) {
			if err := r.st.SetNextEpisode(r.sh.ID, 3, time.Now().Add(-time.Hour)); err != nil {
				t.Fatal(err)
			}
		},
		"only other relations": func(t *testing.T, r *sequelRig) {
			r.site["/anime/akane-banashi"] = page("Akane-banashi", "Finished",
				strings.ReplaceAll(akaneSequelTile, ">Sequel<", ">Side Story<"))
		},
		"already added": func(t *testing.T, r *sequelRig) {
			sh, err := r.st.CreateShow("Akane-banashi 2nd Season", nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := r.st.SetSlug(sh.ID, "akane-banashi-2nd-season"); err != nil {
				t.Fatal(err)
			}
			r.read()
			// Deleting it is a decision, not an invitation to suggest it.
			if err := r.st.DeleteShow(sh.ID); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			r := newSequelRig(t)
			setup(t, r)
			r.read()
			if len(r.sent) != 0 {
				t.Errorf("sent %q, want nothing", r.sent[0].Get("Title"))
			}
		})
	}
}

// TestSequelAlertRetries: an alert that could not be sent, or a sequel page
// that could not be read, is tried again rather than lost.
func TestSequelAlertRetries(t *testing.T) {
	r := newSequelRig(t)
	r.fail = true
	r.read()
	r.fail = false

	sequel := r.site["/anime/akane-banashi-2nd-season"]
	delete(r.site, "/anime/akane-banashi-2nd-season")
	r.read()
	if len(r.sent) != 0 {
		t.Fatalf("sent %d messages before anything worked", len(r.sent))
	}
	r.site["/anime/akane-banashi-2nd-season"] = sequel

	r.read()
	if len(r.sent) != 1 {
		t.Errorf("sent %d messages, want 1 once both work", len(r.sent))
	}
}

// TestSequelMessageWording: the date is only mentioned when there is one, and
// without an address for the phone to call there is no button.
func TestSequelMessageWording(t *testing.T) {
	now := time.Now()
	sh := &store.Show{CanonicalName: "Himekishi-sama no Himo (The Kept Man of the Princess Knight): Release Date, Premiere Countdown & Streams"}
	rel := schedule.Related{Slug: "x", Title: "X"}
	cases := []struct {
		sequel schedule.Show
		want   string
	}{
		{schedule.Show{Status: "Upcoming"}, "Himekishi-sama no Himo is complete."},
		{schedule.Show{Status: "Ongoing", AirsAt: now.AddDate(0, -1, 0)}, "Himekishi-sama no Himo is complete. The sequel is already airing."},
		{schedule.Show{Status: "Finished"}, "Himekishi-sama no Himo is complete. The sequel has already finished airing."},
	}
	for _, c := range cases {
		m, err := sequelMessage(sh, rel, &c.sequel, "", now)
		if err != nil {
			t.Fatal(err)
		}
		if m.Body != c.want {
			t.Errorf("body = %q, want %q", m.Body, c.want)
		}
		if m.Title != "Sequel listed: X" {
			t.Errorf("title = %q", m.Title)
		}
		if m.Button != nil {
			t.Error("a button with nowhere to send its request")
		}
	}
}
