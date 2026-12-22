package web

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Ebonhawk3829/kishizu/internal/download"
	"github.com/Ebonhawk3829/kishizu/internal/episode"
)

func TestStuckDownloadCanBeRegrabbed(t *testing.T) {
	srv := testServer(t)
	sh, err := srv.st.CreateShow("Show", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		n        int
		from, to episode.State
	}{{5, episode.Downloading, episode.Wanted}, {6, episode.Blocked, episode.Blocked}} {
		if err := srv.st.UpsertEpisode(sh.ID, c.n, c.from, "A", "r"); err != nil {
			t.Fatal(err)
		}
		rec := post(t, srv, "/api/unlatch", fmt.Sprintf(`{"show_id":%d,"episode":%d}`, sh.ID, c.n))
		ep, _ := srv.st.GetEpisode(sh.ID, c.n)
		if ep.State != c.to || !strings.Contains(rec.Body.String(), string(c.to)) {
			t.Errorf("%s -> %s, reply %s", c.from, ep.State, rec.Body)
		}
	}
}

func TestRegrabTargetsTheStuckEpisode(t *testing.T) {
	srv := testServer(t)
	sh, _ := srv.st.CreateShow("Show", nil)
	_ = srv.st.SetGroupOffset(sh.ID, "G", 0, "t")
	_ = srv.st.UpsertEpisode(sh.ID, 1, episode.Downloaded, "A", "r") // next to watch
	_ = srv.st.UpsertEpisode(sh.ID, 2, episode.Downloading, "B", "r")
	rec := get(t, srv, "/shows")
	if !strings.Contains(rec.Body.String(), `"regrab":2`) {
		t.Errorf("Re-grab would act on the wrong episode: %s", rec.Body)
	}
}

func TestAdoptionFailureLeavesNothingBehind(t *testing.T) {
	srv, st := testServerWithAdopt(t)
	dl := &download.Fake{Err: errors.New("down")}
	srv.SetAdopt(t.TempDir(), t.TempDir(), dl)
	var files []map[string]any
	for i := 13; i <= 24; i++ {
		files = append(files, map[string]any{"name": fmt.Sprintf("Show - %d.mkv", i), "include": true, "episode": i})
	}
	body := map[string]any{"title": "Show", "info_hash": "H", "files": files}
	if rec := postJSON(t, srv, "/api/adopt", body); rec.Code != http.StatusBadGateway {
		t.Fatalf("client down: %d %s", rec.Code, rec.Body)
	}
	if shows, _ := st.ListShows(); len(shows) != 0 {
		t.Error("the failed adoption left a show behind")
	}
	dl.Err = nil
	if rec := postJSON(t, srv, "/api/adopt", body); rec.Code != http.StatusOK {
		t.Fatalf("trying again: %d %s", rec.Code, rec.Body)
	}
	shows, _ := st.ListShows()
	ep, _ := st.GetEpisode(shows[0].ID, 13)
	if ep == nil || ep.ReleaseTitle != "Show - 13.mkv" {
		t.Errorf("episode 13 = %+v, want its own file recorded", ep)
	}
}

func TestWebhookRespectsSeasons(t *testing.T) {
	for _, c := range []struct {
		series string
		season string
		want   string // show marked, "" for none
	}{
		{"Clevatess", `"ParentIndexNumber":1,`, ""},
		{"Clevatess", `"ParentIndexNumber":2,`, "Clevatess Season 2"},
		{"Clevatess", ``, "Clevatess Season 2"},
		{"Clevatess Season 2", `"ParentIndexNumber":1,`, "Clevatess Season 2"}, // kishizu's own folder
		{"Frieren", `"ParentIndexNumber":1,`, "Frieren"},
		{"Frieren", `"ParentIndexNumber":0,`, ""}, // a special
	} {
		srv := testServer(t)
		_, _ = srv.st.CreateShow("Clevatess Season 2", []string{"Clevatess"})
		_, _ = srv.st.CreateShow("Frieren", nil)
		post(t, srv, "/api/webhook", fmt.Sprintf(`{"Event":"item.markplayed","Item":{"SeriesName":%q,%s"IndexNumber":5}}`, c.series, c.season))
		got := ""
		shows, _ := srv.st.ListShows()
		for _, sh := range shows {
			if ep, _ := srv.st.GetEpisode(sh.ID, 5); ep != nil && ep.State == episode.Watched {
				got += sh.CanonicalName
			}
		}
		if got != c.want {
			t.Errorf("%s %s marked %q, want %q", c.series, c.season, got, c.want)
		}
	}
}

func TestSettingsThatWouldStopStartupAreRefused(t *testing.T) {
	for _, c := range []struct {
		mode, after, interval string
		ok                    bool
	}{
		{"after", "7d", "5m", true}, {"immediate", "", "5m", true}, {"off", "", "5m", true},
		{"after", "", "5m", false}, {"after", "soon", "5m", false}, {"bogus", "", "5m", false},
		{"immediate", "", "0s", false},
	} {
		srv, _, _ := testServerWithConfig(t)
		rec := postJSON(t, srv, "/api/config", map[string]any{"library": "/l", "staging": "/s",
			"interval": c.interval, "delete": c.mode, "delete_after": c.after})
		if (rec.Code == http.StatusOK) != c.ok {
			t.Errorf("%+v: %d %s", c, rec.Code, rec.Body)
		}
	}
}

func TestSavingKeepsShowComments(t *testing.T) {
	srv, _, path := testServerWithConfig(t)
	shows := "shows:\n  # my note\n  - name: A\n    watched: 1\n# trailing\n  - name: B\n    watched: 0\n"
	if err := os.WriteFile(path, []byte("server:\n  library: /l\n  staging: /s\n"+shows), 0o644); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if rec := postJSON(t, srv, "/api/config", map[string]any{"library": "/l", "staging": "/s"}); rec.Code != http.StatusOK {
			t.Fatal(rec.Body)
		}
	}
	if b, _ := os.ReadFile(path); strings.Count(string(b), shows) != 1 {
		t.Errorf("show list changed:\n%s", b)
	}
}

func TestOtherWebsitesCannotAct(t *testing.T) {
	srv := testServer(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = srv.ListenAndServe(ctx, addr); close(done) }()
	defer func() { stop(); <-done }()

	for origin, blocked := range map[string]bool{"https://evil.example": true, "http://" + addr: false, "": false} {
		var resp *http.Response
		for range 50 {
			req, _ := http.NewRequest(http.MethodPost, "http://"+addr+"/api/watched", strings.NewReader("{}"))
			if origin != "" {
				req.Header.Set("Origin", origin)
			}
			if resp, err = http.DefaultClient.Do(req); err == nil {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if (resp.StatusCode == http.StatusForbidden) != blocked {
			t.Errorf("origin %q: %d", origin, resp.StatusCode)
		}
	}
}
