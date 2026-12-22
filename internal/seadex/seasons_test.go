package seadex

import (
	"fmt"
	"testing"
)

func TestOtherSeasonsAreNotProposed(t *testing.T) {
	got := ClassifyFiles([]File{{Name: "Show.S02E01.mkv"}, {Name: "Show.S02E02.mkv"}, {Name: "Show.S01E01.mkv"}, {Name: "Show.S00E01.mkv"}})
	for i, want := range []bool{true, true, false, false} {
		if got[i].Include != want || got[i].Extra == want {
			t.Errorf("%s: include %v (%s)", got[i].Name, got[i].Include, got[i].Why)
		}
	}
}

func TestSecondHalfSeasonIsInRange(t *testing.T) {
	var files []File
	var sel []Selected
	for i := 13; i <= 24; i++ {
		name := fmt.Sprintf("[sam] Show - %d.mkv", i)
		files = append(files, File{Name: name})
		sel = append(sel, Selected{Name: name, Episode: i})
	}
	if err := Validate(sel, MaxEpisode(ClassifyFiles(files))); err != nil {
		t.Error(err)
	}
}
