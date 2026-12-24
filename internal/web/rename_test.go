package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/Ebonhawk3829/kishizu/internal/episode"
	"github.com/Ebonhawk3829/kishizu/internal/schedule"
	"github.com/Ebonhawk3829/kishizu/internal/store"
)

const longName = "Majutsu wo Kiwamete Tabi ni Deta Tensei Elf, Moteamashita Jumyou de Ikeru Densetsu to Naru"

func renamePath(id int64) string { return fmt.Sprintf("/api/shows/%d/rename", id) }

// TestRenameKeepsTheOldName: the show and its folder get the short name, and
// releases are still found under the full title.
func TestRenameKeepsTheOldName(t *testing.T) {
	srv, st := testServerWithStore(t)
	sh, err := st.CreateShow(longName, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Where the show stands before its first episode, and one marked as
	// watched elsewhere: neither has a file.
	if err := st.UpsertEpisode(sh.ID, 1, episode.Watched, "", ""); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertEpisode(sh.ID, 2, episode.Wanted, "", ""); err != nil {
		t.Fatal(err)
	}
	// Even when the user has removed the full title from the list of names.
	if err := st.RemoveAlias(sh.ID, longName); err != nil {
		t.Fatal(err)
	}

	rec := postJSON(t, srv, renamePath(sh.ID), map[string]string{"name": "  Majutsu  Tensei Elf "})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	got, err := st.GetShow(sh.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.CanonicalName != "Majutsu Tensei Elf" {
		t.Errorf("name = %q", got.CanonicalName)
	}
	if !slices.Contains(got.Aliases, longName) {
		t.Errorf("aliases = %q, want the old name kept", got.Aliases)
	}
}

func TestRenameRefusals(t *testing.T) {
	srv, st := testServerWithStore(t)
	sh, _ := st.CreateShow(longName, nil)
	if _, err := st.CreateShow("Isekai: Munchkin", nil); err != nil {
		t.Fatal(err)
	}
	check := func(what, name string, want int) {
		t.Helper()
		rec := postJSON(t, srv, renamePath(sh.ID), map[string]string{"name": name})
		if rec.Code != want {
			t.Errorf("%s: status = %d, want %d: %s", what, rec.Code, want, rec.Body)
		}
	}
	check("empty", "  ", http.StatusBadRequest)
	check("only punctuation", "???", http.StatusBadRequest)
	check("too long", strings.Repeat("a", 101), http.StatusBadRequest)
	check("another show's folder", "isekai munchkin", http.StatusConflict)

	for _, ep := range []struct {
		state episode.State
		hash  string
	}{{episode.Downloading, "h"}, {episode.Downloaded, ""}, {episode.Deleted, "h"}} {
		_ = st.DeleteShow(sh.ID)
		sh, _ = st.CreateShow(longName, nil)
		if err := st.UpsertEpisode(sh.ID, 1, ep.state, ep.hash, ""); err != nil {
			t.Fatal(err)
		}
		check(string(ep.state), "Majutsu Tensei Elf", http.StatusConflict)
	}
	if got, _ := st.GetShow(sh.ID); got.CanonicalName != longName {
		t.Errorf("a refused rename changed the name to %q", got.CanonicalName)
	}
}

// TestNamesPanelSaysIfRenamable: the panel disables the control rather than
// offering one that will be refused.
func TestNamesPanelSaysIfRenamable(t *testing.T) {
	srv, st := testServerWithStore(t)
	sh, _ := st.CreateShow(longName, nil)
	get := func() (name string, can bool) {
		t.Helper()
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, httptest.NewRequest("GET", fmt.Sprintf("/api/shows/%d/names", sh.ID), nil))
		var r struct {
			Name      string `json:"name"`
			CanRename bool   `json:"can_rename"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &r); err != nil {
			t.Fatalf("%v: %s", err, rec.Body)
		}
		return r.Name, r.CanRename
	}
	if name, can := get(); name != longName || !can {
		t.Errorf("before any download: %q, %v", name, can)
	}
	_ = st.UpsertEpisode(sh.ID, 1, episode.Downloading, "h", "t")
	if _, can := get(); can {
		t.Error("still renamable with an episode downloading")
	}
}

// TestCardLinksToTheSchedulePage: the name opens the show's page, and a show
// without one stays plain text.
func TestCardLinksToTheSchedulePage(t *testing.T) {
	srv, st := testServerWithStore(t)
	with, _ := st.CreateShow("Kagurabachi", nil)
	if err := st.SetSlug(with.ID, "kagurabachi"); err != nil {
		t.Fatal(err)
	}
	without, _ := st.CreateShow("Adopted Film", nil)
	_ = st.SetSource(without.ID, store.SourceSeaDex)

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/shows", nil))

	node := nodeAvailable(t)
	cmd := exec.Command(node, "-")
	cmd.Stdin = strings.NewReader(domStub + "\n" + extractScript(t) + "\n" +
		"console.log(" + rec.Body.String() + ".map(card).join('\\n'));")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	html := string(out)
	if want := `<a href="` + schedule.ShowURL("kagurabachi") + `" target="_blank" rel="noopener">Kagurabachi</a>`; !strings.Contains(html, want) {
		t.Errorf("no link to the schedule page in:\n%s", html)
	}
	if !strings.Contains(html, `title="Adopted Film">Adopted Film</div>`) {
		t.Errorf("a show with no page should be plain text:\n%s", html)
	}
}
