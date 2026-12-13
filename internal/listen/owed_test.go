package listen

import (
	"fmt"
	"testing"
	"time"

	"github.com/Ebonhawk3829/kishizu/internal/episode"
	"github.com/Ebonhawk3829/kishizu/internal/nyaa"
)

func due(t *testing.T, l *Listener, id int64) bool {
	t.Helper()
	for sh := range l.DueShows(5 * time.Minute) {
		if sh.ID == id {
			return true
		}
	}
	return false
}

// The schedule flips to Finished as the final episode airs. The final
// episode has no download yet, so it is still hunted (Kantei Skill ep12).
func TestFinishedShowStillHuntsUndownloadedEpisode(t *testing.T) {
	st := testStore(t)
	sh, _ := st.CreateShow("Kantei Skill 3rd Season", []string{"Kantei Skill 3rd Season"})
	for i := 1; i <= 11; i++ {
		_ = st.UpsertEpisode(sh.ID, i, episode.Deleted, "", "")
	}
	_ = st.SetNextEpisode(sh.ID, 12, time.Now().Add(-6*time.Hour))
	_ = st.SetGroupOffset(sh.ID, "Doomdos", 0, "training")
	_ = st.SetAiringStatus(sh.ID, "Finished")
	l := New(st, nil)
	if !due(t, l, sh.ID) {
		t.Fatal("finished show with an undownloaded final episode is not hunted")
	}
	_ = st.UpsertEpisode(sh.ID, 12, episode.Downloading, "h", "t")
	if due(t, l, sh.ID) {
		t.Error("every episode downloaded and the season finished: should be complete, not polled")
	}
}

// Watching is irrelevant to what downloads. Ep1-5 have aired and none are
// watched or downloaded: all five are grabbed, whatever their age.
func TestEveryReleasedEpisodeDownloadsRegardlessOfWatching(t *testing.T) {
	for _, weeksAgo := range []int{1, 3, 6} {
		st := testStore(t)
		sh, _ := st.CreateShow("Tomb Raider King", []string{"Tomb Raider King"})
		_ = st.SetGroupOffset(sh.ID, "ToonsHub", 0, "training")
		premiere := time.Now().AddDate(0, 0, -7*weeksAgo-28)
		for ep := 1; ep <= 6; ep++ {
			_ = st.SetNextEpisode(sh.ID, ep, premiere.AddDate(0, 0, 7*(ep-1)))
		}
		// Ep1 downloaded and watched long ago; the rest never downloaded.
		_ = st.UpsertEpisode(sh.ID, 1, episode.Deleted, "", "")
		l := New(st, nil)
		if !due(t, l, sh.ID) {
			t.Errorf("%d weeks on: show with owed episodes is not hunted", weeksAgo)
		}
		for ep := 2; ep <= 5; ep++ {
			it := nyaa.Item{InfoHash: fmt.Sprint("H", ep), Seeders: 10,
				Title:   fmt.Sprintf("[ToonsHub] Tomb Raider King S01E%02d 1080p WEB-DL", ep),
				PubDate: premiere.AddDate(0, 0, 7*(ep-1)).Add(2 * time.Hour)}
			if d := l.evaluate(sh, mustMatcher(t, st, sh), it); !d.Grab {
				t.Errorf("%d weeks on: ep%d not grabbed: %s", weeksAgo, ep, d.Reason)
			}
		}
	}
}

// A release from before the season began is from an earlier season.
func TestReleaseFromBeforeSeasonIsRejected(t *testing.T) {
	st := testStore(t)
	sh, _ := st.CreateShow("Tomb Raider King", []string{"Tomb Raider King"})
	_ = st.SetGroupOffset(sh.ID, "ToonsHub", 0, "training")
	_ = st.SetNextEpisode(sh.ID, 4, time.Now().AddDate(0, 0, 2))
	l := New(st, nil)
	it := nyaa.Item{InfoHash: "OLD", Seeders: 10,
		Title:   "[ToonsHub] Tomb Raider King S01E02 1080p WEB-DL",
		PubDate: time.Now().AddDate(0, -4, 0)}
	if d := l.evaluate(sh, mustMatcher(t, st, sh), it); d.Grab {
		t.Error("release from four months before the season was grabbed")
	}
}

// A show with no air dates yet is upcoming: never announced as needing
// training, however often the due check runs (v1.6.0 pinged all of them).
func TestUnscheduledShowIsNotAnnounced(t *testing.T) {
	st := testStore(t)
	sh, _ := st.CreateShow("Kagurabachi", []string{"Kagurabachi"})
	_ = st.SetAiringStatus(sh.ID, "Upcoming")
	l := New(st, nil)
	pinged := 0
	l.OnUntrained = func(string) { pinged++ }
	for i := 0; i < 3; i++ {
		if due(t, l, sh.ID) {
			t.Fatal("unscheduled untrained show is due")
		}
	}
	if pinged != 0 {
		t.Errorf("pinged %d times for a show with no air dates", pinged)
	}
	// Even with a stray episode row left by v1.6.0.
	_ = st.StampExposure(sh.ID, 1)
	if due(t, l, sh.ID) || pinged != 0 {
		t.Errorf("stray row made it due (pinged %d)", pinged)
	}
	if n, at, _ := st.NextEpisode(sh.ID); at != nil {
		t.Errorf("anchor %d at %v: exposure read as an air time", n, at)
	}
	// Trained, it keeps the slow safety-net poll.
	_ = st.SetGroupOffset(sh.ID, "SubsPlease", 0, "training")
	if !due(t, l, sh.ID) {
		t.Error("trained unscheduled show lost its legacy poll")
	}
}
