package match

import "testing"

// Jujutsu Kaisen's Culling Game part 2: the schedule says Season 4, groups
// write S03. Untaught, the release is held back from downloading but shown in
// training; once Doomdos's label is taught, it matches.
func TestGroupSeasonOverridesSchedule(t *testing.T) {
	m := &MemShow{Name: "Jujutsu Kaisen: Shimetsu Kaiyuu - Kouhen",
		Alias:   []string{"JUJUTSU KAISEN Season 4: The Culling Game Part 2", "Jujutsu Kaisen 4th Season"},
		Offsets: map[string]int{"Doomdos": 12}}
	title := "[Doomdos] - Jujutsu Kaisen - S03E13 [1080p IQ WEB-DL]"

	if r := Match(m, title); r.Matched {
		t.Fatalf("untaught S03 matched a season-4 show: %+v", r)
	}
	if r := MatchAnySeason(m, title); !r.Matched || r.SeasonNote == "" {
		t.Fatalf("training should show it with a season note: %+v", r)
	}

	m.Seasons = map[string]int{"Doomdos": 3}
	if r := Match(m, title); !r.Matched || r.Episode != 1 {
		t.Errorf("taught S03 not matched: %+v", r)
	}
	// The same group's other season is still a different season.
	if r := Match(m, "[Doomdos] - Jujutsu Kaisen - S02E13 [1080p IQ WEB-DL]"); r.Matched {
		t.Errorf("S02 matched once Doomdos is known to write S03: %+v", r)
	}
}

// Tougen Anki: two groups, two labels, one show.
func TestTwoGroupsTwoLabels(t *testing.T) {
	m := &MemShow{Name: "Tougen Anki: Nikko Kegon no Taki-hen",
		Alias:   []string{"Tougen Anki Season 2"},
		Offsets: map[string]int{"VARYG": 0, "Doomdos": 0},
		Seasons: map[string]int{"VARYG": 2, "Doomdos": 1}}
	if r := Match(m, "[Doomdos] - Tougen Anki - S01E03 [1080p]"); !r.Matched {
		t.Errorf("Doomdos S01 rejected: %+v", r)
	}
}
