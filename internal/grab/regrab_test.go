package grab

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Ebonhawk3829/kishizu/internal/episode"
	"github.com/Ebonhawk3829/kishizu/internal/store"
)

func put(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func contents(path string) string { b, _ := os.ReadFile(path); return string(b) }

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// trackedShow is an airing show whose group G numbers from 1.
func trackedShow(t *testing.T) (*store.Store, *store.Show, *Reconciler) {
	t.Helper()
	st := newTestStore(t)
	sh, err := st.CreateShow("Show", nil)
	must(t, err)
	must(t, st.SetGroupOffset(sh.ID, "G", 0, "t"))
	return st, sh, NewWithScheme(st, t.TempDir(), t.TempDir(), nil)
}

func stateOf(t *testing.T, st *store.Store, sh *store.Show, n int) *store.Episode {
	t.Helper()
	ep, err := st.GetEpisode(sh.ID, n)
	must(t, err)
	return ep
}

func TestRegrabReplacesTheBadCopy(t *testing.T) {
	for _, ext := range []string{".mkv", ".mp4"} {
		st, sh, r := trackedShow(t)
		old := filepath.Join(r.Library, "Show", "Show - E05.mkv")
		put(t, old, "BAD")
		must(t, st.UpsertEpisode(sh.ID, 5, episode.Downloading, "A", "[Old] Show - 05"))
		must(t, st.FinaliseEpisode(sh.ID, 5, old))
		must(t, st.Unlatch(sh.ID, 5))
		must(t, st.UpsertEpisode(sh.ID, 5, episode.Downloading, "B", "[G] Show - 05"))

		// Nothing has arrived: the old copy stays, and is not the new one.
		must(t, r.Reconcile())
		if ep := stateOf(t, st, sh, 5); ep.State != episode.Downloading || contents(old) != "BAD" {
			t.Fatalf("before arrival: state %s, library %q", ep.State, contents(old))
		}
		put(t, filepath.Join(r.Staging, "Show", "[G] Show - 05"+ext), "GOOD")
		must(t, r.Reconcile())
		ep := stateOf(t, st, sh, 5)
		if ep.State != episode.Downloaded || contents(ep.FilePath) != "GOOD" {
			t.Errorf("%s: state %s, file %q", ext, ep.State, contents(ep.FilePath))
		}
		if files, _ := mediaFiles(r.Library); len(files) != 1 {
			t.Errorf("%s: library holds %v, want only the new copy", ext, files)
		}
	}
}

func TestCrashAfterMoveIsHealed(t *testing.T) {
	st, sh, r := trackedShow(t)
	must(t, st.UpsertEpisode(sh.ID, 5, episode.Downloading, "A", "[G] Show - 05"))
	final := filepath.Join(r.Library, "Show", "Show - E05.mkv")
	put(t, final, "x")
	must(t, st.SetFilePath(sh.ID, 5, final)) // recorded before the move
	must(t, r.Reconcile())
	if ep := stateOf(t, st, sh, 5); ep.State != episode.Downloaded {
		t.Errorf("state %s, want the finished move recognised", ep.State)
	}
}

func adoptedPack(t *testing.T, title func(int) string, eps []int, names ...string) (*store.Store, *store.Show, *Reconciler) {
	t.Helper()
	st := newTestStore(t)
	sh, err := st.CreateShow("Show", nil)
	must(t, err)
	must(t, st.SetSource(sh.ID, store.SourceSeaDex))
	for _, n := range eps {
		must(t, st.UpsertEpisode(sh.ID, n, episode.Downloading, "H", title(n)))
	}
	r := NewWithScheme(st, t.TempDir(), t.TempDir(), nil)
	for _, n := range names {
		put(t, filepath.Join(r.Staging, "Show", "pack", n), n)
	}
	must(t, r.Reconcile())
	return st, sh, r
}

func TestExtrasNeverReplaceAnEpisode(t *testing.T) {
	for _, c := range []struct{ real, extra string }{
		{"[sam] Show - 01 [BD].mkv", "[sam] Show OVA - 01 [BD].mkv"},
		{"[sam] Show OVA - 01 [BD].mkv", "[sam] Show - 01 [BD].mkv"}, // the user picked the OVA
		{"Show.S01E01.mkv", "Show.S00E01.mkv"},
		{"Show.S01E01.mkv", "Show.S02E01.mkv"},
	} {
		st, sh, _ := adoptedPack(t, func(int) string { return c.real }, []int{1}, c.real, c.extra)
		if got := contents(stateOf(t, st, sh, 1).FilePath); got != c.real {
			t.Errorf("episode 1 is %q, want %q", got, c.real)
		}
	}
	// Adopted before each file was recorded: the number is all there is.
	for _, extra := range []string{"Show OVA - 01.mkv", "Show.S00E01.mkv", "Show.S02E01.mkv"} {
		names := []string{"Show.S01E01.mkv", "Show.S01E02.mkv", extra}
		st, sh, _ := adoptedPack(t, func(int) string { return "Show" }, []int{1, 2}, names...)
		if got := contents(stateOf(t, st, sh, 1).FilePath); got != names[0] {
			t.Errorf("episode 1 is %q beside %s", got, extra)
		}
	}
}

func TestWatchedWhileDownloading(t *testing.T) {
	st, sh, r := trackedShow(t)
	must(t, st.UpsertEpisode(sh.ID, 5, episode.Downloading, "A", "[G] Show - 05"))
	must(t, st.UpsertEpisode(sh.ID, 5, episode.Watched, "", ""))
	staged := filepath.Join(r.Staging, "Show", "[G] Show - 05.mkv")

	put(t, staged, "x")
	must(t, r.Reconcile())
	ep := stateOf(t, st, sh, 5)
	if ep.State != episode.Watched || contents(ep.FilePath) != "x" || contents(staged) != "" {
		t.Fatalf("state %s, path %q: want it filed as watched, for the sweep to delete", ep.State, ep.FilePath)
	}

	must(t, st.UpsertEpisode(sh.ID, 5, episode.Deleted, "", ""))
	put(t, staged, "late duplicate")
	must(t, r.Reconcile())
	if contents(staged) != "" {
		t.Error("a file for a deleted episode stays in staging forever")
	}
}
