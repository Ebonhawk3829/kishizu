package names

import (
	"reflect"
	"strings"
	"testing"
)

func TestClean(t *testing.T) {
	cases := map[string][]string{
		"Himekishi-sama no Himo (The Kept Man of the Princess Knight): Release Date, Premiere Countdown & Streams": {
			"Himekishi-sama no Himo", "The Kept Man of the Princess Knight"},
		"Tougen Anki: Nikko Kegon no Taki-hen": {"Tougen Anki: Nikko Kegon no Taki-hen"},
		"Mushoku Tensei III: Isekai Ittara Honki Dasu Part 2 (Mushoku Tensei: Jobless Reincarnation Season 3 Part 2)": {
			"Mushoku Tensei III: Isekai Ittara Honki Dasu Part 2", "Mushoku Tensei: Jobless Reincarnation Season 3 Part 2"},
		"Spy x Family (2026)": {"Spy x Family (2026)"},
		"Dragon Ball Super: Beerus: Episode 12 Release Date & Countdown": {"Dragon Ball Super: Beerus"},
		"Akane-banashi: Episodes, Streams & Where to Watch":              {"Akane-banashi"},
	}
	for in, want := range cases {
		if got := Clean(in); !reflect.DeepEqual(got, want) {
			t.Errorf("Clean(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestStripSeason(t *testing.T) {
	cases := map[string]string{
		"Tensei Kizoku, Kantei Skill de Nariagaru 3rd Season":                                     "Tensei Kizoku, Kantei Skill de Nariagaru",
		"As a Reincarnated Aristocrat, I'll Use My Appraisal Skill to Rise in the World Season 3": "As a Reincarnated Aristocrat, I'll Use My Appraisal Skill to Rise in the World",
		"Tensei shitara Slime Datta Ken 4th Season Part 2":                                        "Tensei shitara Slime Datta Ken",
		"Mushoku Tensei III": "Mushoku Tensei",
		"Kaiju No. 8":        "Kaiju No. 8",
		"Overgeared":         "Overgeared",
		"Diamond no Ace act II: Second Season Part 2":      "Diamond no Ace act",
		"JUJUTSU KAISEN Season 4: The Culling Game Part 2": "JUJUTSU KAISEN The Culling Game",
		"One Punch Man Third Season Part Two":              "One Punch Man",
	}
	for in, want := range cases {
		if got := StripSeason(in); got != want {
			t.Errorf("StripSeason(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestForIndexer(t *testing.T) {
	if got := ForIndexer(`Re:ZERO -Starting Life in Another World- Season 3`); got != "Re:ZERO Starting Life in Another World Season 3" {
		t.Errorf("got %q", got)
	}
	if got := ForIndexer(`Game Sekai Tensei "Dankatsu"`); got != "Game Sekai Tensei Dankatsu" {
		t.Errorf("got %q", got)
	}
}

// The Kantei Skill case: the names it had all said "3rd Season" or "Season 3",
// and every group wrote S03E12. One of the searches must not.
func TestSearchesKantei(t *testing.T) {
	qs := Searches([]string{
		"Tensei Kizoku, Kantei Skill de Nariagaru 3rd Season",
		"As a Reincarnated Aristocrat, I'll Use My Appraisal Skill to Rise in the World 3rd Season",
		"As a Reincarnated Aristocrat, I'll Use My Appraisal Skill to Rise in the World Season 3",
	})
	found := false
	for _, q := range qs {
		if q == "Tensei Kizoku, Kantei Skill de Nariagaru" {
			found = true
		}
		if strings.Contains(strings.ToLower(q), "season") && len(qs) == 1 {
			t.Errorf("only seasoned queries: %q", qs)
		}
	}
	if !found {
		t.Errorf("no season-free query: %q", qs)
	}
}

func TestSearchesTougen(t *testing.T) {
	qs := Searches([]string{"Tougen Anki: Nikko Kegon no Taki-hen"})
	if qs[0] != "Tougen Anki" {
		t.Errorf("broadest query = %q, want Tougen Anki (all: %q)", qs[0], qs)
	}
}

func TestSearchesJunkName(t *testing.T) {
	qs := Searches([]string{"Himekishi-sama no Himo (The Kept Man of the Princess Knight): Release Date, Premiere Countdown & Streams"})
	for _, q := range qs {
		if strings.Contains(q, "Release Date") || strings.Contains(q, "(") {
			t.Errorf("junk in query %q", q)
		}
	}
	if len(qs) != 2 {
		t.Errorf("want the two clean names, got %q", qs)
	}
}
