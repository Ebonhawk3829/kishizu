package web

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/Ebonhawk3829/kishizu/internal/nyaa"
	"github.com/Ebonhawk3829/kishizu/internal/store"
)

// Training shows the whole season: a release of episode 1 from five weeks
// ago is kept; one from last season is not.
func TestTrainingWindowIsTheWholeSeason(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	sh, _ := st.CreateShow("Show", nil)
	premiere := time.Now().AddDate(0, 0, -35)
	for ep := 1; ep <= 6; ep++ {
		_ = st.SetNextEpisode(sh.ID, ep, premiere.AddDate(0, 0, 7*(ep-1)))
	}
	items := []nyaa.Item{
		{Title: "ep1", PubDate: premiere.Add(2 * time.Hour)},
		{Title: "last season", PubDate: premiere.AddDate(0, -4, 0)},
	}
	got := filterToSeason(st, items, sh)
	if len(got) != 1 || got[0].Title != "ep1" {
		t.Errorf("kept %v, want only ep1", got)
	}
}
