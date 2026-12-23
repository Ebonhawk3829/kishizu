package schedule

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// showPage is a trimmed copy of a real animeschedule.net show page. Only the
// parts ParseShow reads are kept, in the order they appear in the document.
//
// The alternative-names block is deliberately included twice: the site renders
// it once for mobile and once for desktop, and the parser must not double up.
const showPage = `<html><head>
<title>Re:Zero kara Hajimeru Isekai Seikatsu 4 (Re:Zero - Starting Life in Another World 4) | AnimeSchedule</title>
<meta property="og:image" content="https://img.animeschedule.net/production/assets/public/img/anime/jpg/default/re-zero-4-abc123.jpg">
</head><body>
<section id="information-section-small" class="section-content">
    <div class="information-content-wrapper"><h3>Type</h3>
        <a href="/media-types/tv" class="information-link">TV</a></div>
    <div class="information-content-wrapper"><h3>Season</h3>
        <a href="/seasons/spring-2026" class="information-link">Spring 2026</a></div>
    <div class="information-content-wrapper"><h3>Status</h3><div>Ongoing</div></div>
    <div class="information-content-wrapper"><h3>Episodes</h3>
        <div itemprop="numberOfEpisodes">19</div></div>
    <div class="information-content-wrapper"><h3>Release Date</h3>
        <time id="start-date-mobile" itemprop="startDate" datetime="2026-04-08">Apr 08, 2026</time></div>
</section>
<div id="release-times-section" class="section-content">
    <div class="release-time-wrapper release-time-wrapper-raw">
        <h3 class="release-time-type-text release-time-type-raw">
            <span class="release-time-episode-number">Episode 1</span> Raw: </h3>
        <time id="release-time-raw" class="release-time" datetime="2026-04-08T23:00&#43;10:00">Wednesday 08 Apr, 11:00 PM</time>
    </div>
</div>
<section id="alternative-names-section-small" class="section-content">
    <div class="alternative-name-wrapper">
        <span class="alternative-name-heading">Romaji</span>
        <div class="alternative-name">Re:Zero kara Hajimeru Isekai Seikatsu 4</div>
    </div>
    <div class="alternative-name-wrapper">
        <span class="alternative-name-heading">English</span>
        <div class="alternative-name" itemprop="alternateName">Re:Zero - Starting Life in Another World 4</div>
    </div>
    <div class="alternative-name-wrapper">
        <span class="alternative-name-heading">Japanese</span>
        <div class="alternative-name" itemprop="alternateName">Re:ゼロから始める異世界生活 4</div>
    </div>
    <div class="alternative-name-wrapper">
        <span class="alternative-name-heading">Abbreviation</span>
        <div class="alternative-name" itemprop="alternateName">ReZero 4</div>
    </div>
    <div class="alternative-name-wrapper">
        <span class="alternative-name-heading">Synonyms</span>
        <div class="alternative-name" itemprop="alternateName">Re:ZERO -Starting Life in Another World- Season 4</div>
        <div class="alternative-name" itemprop="alternateName">Re:Zero kara Hajimeru Isekai Seikatsu 4th Season</div>
    </div>
</section>
<section id="alternative-names-section-large" class="section-content">
    <div class="alternative-name-wrapper">
        <span class="alternative-name-heading">Romaji</span>
        <div class="alternative-name">Re:Zero kara Hajimeru Isekai Seikatsu 4</div>
    </div>
    <div class="alternative-name-wrapper">
        <span class="alternative-name-heading">English</span>
        <div class="alternative-name" itemprop="alternateName">Re:Zero - Starting Life in Another World 4</div>
    </div>
</section>
<div class="links-wrapper">
    <a href="//myanimelist.net/anime/61316/Re_Zero" title="MyAnimeList">MAL</a>
    <a href="//anilist.co/anime/189046/ReZero" title="AniList">AniList</a>
</div>
</body></html>`

func TestParseShow(t *testing.T) {
	sh, err := ParseShow(strings.NewReader(showPage), "re-zero-kara-hajimeru-isekai-seikatsu-4")
	if err != nil {
		t.Fatalf("ParseShow: %v", err)
	}
	if sh.Slug != "re-zero-kara-hajimeru-isekai-seikatsu-4" {
		t.Errorf("Slug = %q", sh.Slug)
	}
	if sh.Episodes != 19 {
		t.Errorf("Episodes = %d, want 19", sh.Episodes)
	}
	if sh.Status != "Ongoing" {
		t.Errorf("Status = %q, want Ongoing", sh.Status)
	}
	if sh.Season != "Spring 2026" {
		t.Errorf("Season = %q, want Spring 2026", sh.Season)
	}
	if sh.MyAnimeListID != 61316 {
		t.Errorf("MyAnimeListID = %d, want 61316", sh.MyAnimeListID)
	}
	// Release Time is episode 1's slot, with an offset. The rendered text is
	// localised to the viewer, so only the datetime attribute is trustworthy —
	// and the offset is HTML-escaped, which parseAirsAt already handles.
	if sh.AirsAt.IsZero() {
		t.Fatal("AirsAt is zero; Release Time block not parsed")
	}
	if got := sh.AirsAt.Format(time.RFC3339); got != "2026-04-08T23:00:00+10:00" {
		t.Errorf("AirsAt = %s, want 2026-04-08T23:00:00+10:00", got)
	}
	// It must carry a real time of day, not midnight: the hunt window is
	// anchored on this, so a midnight anchor shifts it by most of a day.
	if sh.AirsAt.Hour() == 0 && sh.AirsAt.Minute() == 0 {
		t.Error("AirsAt has no time component; expected the broadcast slot")
	}
	// The title carries the parenthesised English gloss; it is the display
	// name, not an alias, so it is kept whole.
	if !strings.Contains(sh.Title, "Re:Zero kara Hajimeru Isekai Seikatsu 4") {
		t.Errorf("Title = %q", sh.Title)
	}
}

// TestParseShowAliases: every name kind is captured, and the duplicated
// mobile/desktop block does not produce duplicates.
func TestParseShowAliases(t *testing.T) {
	sh, err := ParseShow(strings.NewReader(showPage), "slug")
	if err != nil {
		t.Fatalf("ParseShow: %v", err)
	}
	// Japanese is excluded: Nyaa titles are romanised, so it never appears in
	// a release name and only adds noise to the alias set.
	want := []string{
		"Re:Zero kara Hajimeru Isekai Seikatsu 4",
		"Re:Zero - Starting Life in Another World 4",
		"Re:ZERO -Starting Life in Another World- Season 4",
		"Re:Zero kara Hajimeru Isekai Seikatsu 4th Season",
	}
	got := sh.Aliases()
	if len(got) != len(want) {
		t.Fatalf("Aliases = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("Aliases[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

// TestJapaneseAndAbbreviationExcludedFromAliases: neither kind may reach the
// matcher.
//
// Japanese names never appear in Nyaa release titles, which are romanised, so
// they are dead weight — and a short Japanese abbreviation is actively
// dangerous: it scored above the alias threshold against an unrelated show on
// token overlap alone, which silently pointed that show at another show's air
// times. Abbreviations are too short to carry identity for the same reason.
func TestJapaneseAndAbbreviationExcludedFromAliases(t *testing.T) {
	sh, err := ParseShow(strings.NewReader(showPage), "slug")
	if err != nil {
		t.Fatalf("ParseShow: %v", err)
	}
	for _, a := range sh.Aliases() {
		if a == "ReZero 4" {
			t.Error("abbreviation leaked into Aliases()")
		}
		if a == "Re:ゼロから始める異世界生活 4" {
			t.Error("japanese name leaked into Aliases()")
		}
	}
	// The romaji, English and synonym names must still be there.
	want := map[string]bool{
		"Re:Zero kara Hajimeru Isekai Seikatsu 4":           false,
		"Re:Zero - Starting Life in Another World 4":        false,
		"Re:ZERO -Starting Life in Another World- Season 4": false,
		"Re:Zero kara Hajimeru Isekai Seikatsu 4th Season":  false,
	}
	for _, a := range sh.Aliases() {
		if _, ok := want[a]; ok {
			want[a] = true
		}
	}
	for name, found := range want {
		if !found {
			t.Errorf("alias %q missing from Aliases()", name)
		}
	}
}

// TestArtComesFromOGImage: the canonical poster is the og:image meta tag.
//
// Scraping an /anime/jpg/ URL by document order is a guess — the page is full
// of them (related shows, similar-anime thumbnails) and the first one is the
// poster only by accident of layout.
func TestArtComesFromOGImage(t *testing.T) {
	sh, err := ParseShow(strings.NewReader(showPage), "slug")
	if err != nil {
		t.Fatalf("ParseShow: %v", err)
	}
	want := "https://img.animeschedule.net/production/assets/public/img/anime/jpg/default/re-zero-4-abc123.jpg"
	if sh.ImageURL != want {
		t.Errorf("ImageURL = %q, want %q", sh.ImageURL, want)
	}
}

// TestArtFallsBackToPosterPath: if og:image is ever absent the poster is still
// findable by its path. Last resort, not the main path.
func TestArtFallsBackToPosterPath(t *testing.T) {
	page := `<html><head><title>Show | AnimeSchedule</title></head><body>
<img src="https://img.animeschedule.net/production/assets/public/img/anime/jpg/default/some-show-1a2b3c.jpg?w=220">
</body></html>`
	sh, err := ParseShow(strings.NewReader(page), "slug")
	if err != nil {
		t.Fatalf("ParseShow: %v", err)
	}
	if sh.ImageURL == "" {
		t.Error("ImageURL empty; expected the poster-path fallback")
	}
}

// TestJapaneseFilteredFromAnyField: the site files Japanese names under
// "Japanese" but also slips them into "Synonyms", so filtering by field label
// lets them through. Filtering must be by script.
func TestJapaneseFilteredFromAnyField(t *testing.T) {
	page := `<html><head><title>Show | AnimeSchedule</title></head><body>
<section id="alternative-names-section-small" class="section-content">
    <div class="alternative-name-wrapper">
        <span class="alternative-name-heading">Romaji</span>
        <div class="alternative-name">Shangri-La Frontier 3rd Season</div>
    </div>
    <div class="alternative-name-wrapper">
        <span class="alternative-name-heading">Synonyms</span>
        <div class="alternative-name" itemprop="alternateName">神ゲーに挑まんとす〜 3rd season</div>
        <div class="alternative-name" itemprop="alternateName">Shangri-La Frontier Season 3</div>
    </div>
</section></body></html>`
	sh, err := ParseShow(strings.NewReader(page), "slug")
	if err != nil {
		t.Fatalf("ParseShow: %v", err)
	}
	for _, a := range sh.Aliases() {
		if hasJapanese(a) {
			t.Errorf("japanese alias %q survived the filter", a)
		}
	}
	// The romanised synonym in the same block must survive.
	found := false
	for _, a := range sh.Aliases() {
		if a == "Shangri-La Frontier Season 3" {
			found = true
		}
	}
	if !found {
		t.Errorf("romanised synonym was dropped: %v", sh.Aliases())
	}
}

// TestParseShowMissingFieldsAreZero: a sparse page yields zero values rather
// than an error. The site's record is incomplete for shows announced before
// their run is confirmed, and a partial record still beats nothing.
func TestParseShowMissingFieldsAreZero(t *testing.T) {
	sh, err := ParseShow(strings.NewReader(
		`<html><head><title>Some Show | AnimeSchedule</title></head><body></body></html>`), "slug")
	if err != nil {
		t.Fatalf("ParseShow: %v", err)
	}
	if sh.Episodes != 0 || sh.Status != "" || sh.Season != "" {
		t.Errorf("sparse page: eps=%d status=%q season=%q, want all zero",
			sh.Episodes, sh.Status, sh.Season)
	}
	if len(sh.Aliases()) != 0 {
		t.Errorf("sparse page aliases = %v, want none", sh.Aliases())
	}
}

func TestParseShowNoTitleIsError(t *testing.T) {
	if _, err := ParseShow(strings.NewReader("<html></html>"), "slug"); err == nil {
		t.Error("expected an error when no title can be parsed")
	}
}

func TestSlugFromURL(t *testing.T) {
	cases := []struct{ in, want string }{
		{"https://animeschedule.net/anime/re-zero-kara-hajimeru-isekai-seikatsu-4",
			"re-zero-kara-hajimeru-isekai-seikatsu-4"},
		{"animeschedule.net/anime/foo-bar", "foo-bar"},
		{"/anime/foo-bar", "foo-bar"},
		{"https://animeschedule.net/anime/foo-bar?x=1", "foo-bar"},
		{"https://animeschedule.net/anime/foo-bar#frag", "foo-bar"},
		{"  https://animeschedule.net/anime/foo-bar/  ", "foo-bar"},
		// A bare slug is NOT a URL: it is indistinguishable from a plain
		// show name like "Bleach", which would go down the slug path and
		// 404. The browse modal passes slugs directly and never calls this.
		{"foo-bar", ""},
		// Not a schedule URL: a plain show name. Callers reject with a
		// message pointing at the two supported inputs.
		{"BLEACH: Thousand-Year Blood War - The Calamity", ""},
		{"", ""},
	}
	for _, c := range cases {
		if got := SlugFromURL(c.in); got != c.want {
			t.Errorf("SlugFromURL(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// countdownPage mirrors the current animeschedule.net countdown markup: the
// episode is rendered inside the raw countdown's own block, and the wrapper
// carries leadingAiredEpisode rather than the old latestEpisode blob attribute.
const countdownPage = `<html><head>
<title>OVERGEARED | AnimeSchedule</title>
</head><body>
<div id="anime-wrapper" itemid="https://animeschedule.net/anime/overgeared" showID="JXAJ" route="overgeared" leadingAiredEpisode="5" status="Ongoing">
    <div class="countdown-container">
        <div class="countdown-text-container header-countdown-text-raw" title="raw">
            <span>Ep 6</span>
            <span class="countdown-text"> Raw: </span>
        </div>
        <time class="countdown-time countdown-time-raw" datetime="5d 8h 39m" data-countdown-target="2026-11-01T14:30:00Z" data-episode-length-min="23">5d 8h 39m</time>
    </div>
</div>
</body></html>`

func TestParseShowCountdownEpisode(t *testing.T) {
	sh, err := ParseShow(strings.NewReader(countdownPage), "overgeared")
	if err != nil {
		t.Fatalf("ParseShow: %v", err)
	}
	if sh.LatestEpisode != 6 {
		t.Errorf("LatestEpisode = %d, want 6", sh.LatestEpisode)
	}
	want, _ := time.Parse(time.RFC3339, "2026-11-01T14:30:00Z")
	if !sh.NextAirsAt.Equal(want) {
		t.Errorf("NextAirsAt = %v, want %v", sh.NextAirsAt, want)
	}
}

// A show that has not premiered carries leadingAiredEpisode="0" and no
// countdown: it must not invent an episode.
func TestParseShowUnpremieredHasNoEpisode(t *testing.T) {
	page := `<html><head><title>Chainsaw Man: Shikaku-hen | AnimeSchedule</title></head>
<body><div id="anime-wrapper" leadingAiredEpisode="0" status="Upcoming"></div></body></html>`
	sh, err := ParseShow(strings.NewReader(page), "chainsaw-man-shikaku-hen")
	if err != nil {
		t.Fatalf("ParseShow: %v", err)
	}
	if sh.LatestEpisode != 0 {
		t.Errorf("LatestEpisode = %d, want 0", sh.LatestEpisode)
	}
}

// leadingAiredEpisode is the fallback when the raw countdown block carries no
// per-episode span: the next episode is the last aired plus one.
func TestParseShowLeadingAiredFallback(t *testing.T) {
	page := `<html><head><title>Foo | AnimeSchedule</title></head>
<body><div id="anime-wrapper" leadingAiredEpisode="11" status="Ongoing"></div></body></html>`
	sh, err := ParseShow(strings.NewReader(page), "foo")
	if err != nil {
		t.Fatalf("ParseShow: %v", err)
	}
	if sh.LatestEpisode != 12 {
		t.Errorf("LatestEpisode = %d, want 12", sh.LatestEpisode)
	}
}

// The legacy latestEpisode blob attribute still parses.
func TestParseShowLegacyLatestEpisode(t *testing.T) {
	page := `<html><head><title>Foo | AnimeSchedule</title></head>
<body><div id="anime-wrapper" latestEpisode="18" latestEpisodeBaseline="17"></div></body></html>`
	sh, err := ParseShow(strings.NewReader(page), "foo")
	if err != nil {
		t.Fatalf("ParseShow: %v", err)
	}
	if sh.LatestEpisode != 18 {
		t.Errorf("LatestEpisode = %d, want 18", sh.LatestEpisode)
	}
}

func TestParseShowCountdownPresence(t *testing.T) {
	sh, err := ParseShow(strings.NewReader(countdownPage), "overgeared")
	if err != nil {
		t.Fatalf("ParseShow: %v", err)
	}
	if !sh.CountdownPresent {
		t.Error("countdown block present but CountdownPresent=false")
	}
	if sh.Source != SourcePage {
		t.Errorf("Source = %q, want %q", sh.Source, SourcePage)
	}

	// A page with no countdown at all is not "present": the distinction is
	// what lets the refresh clear a genuinely unscheduled show while keeping
	// the cache when a countdown exists but could not be read.
	plain := `<html><head><title>Foo | AnimeSchedule</title></head><body></body></html>`
	sh2, err := ParseShow(strings.NewReader(plain), "foo")
	if err != nil {
		t.Fatalf("ParseShow: %v", err)
	}
	if sh2.CountdownPresent {
		t.Error("no countdown block but CountdownPresent=true")
	}
}

// TestAnchorAction pins the decision that keeps a site change from blanking
// every anchor at once.
func TestAnchorAction(t *testing.T) {
	at := time.Date(2026, 11, 1, 14, 30, 0, 0, time.UTC)
	cases := []struct {
		name string
		sh   Show
		want AnchorAction
	}{
		{"readable countdown", Show{Source: SourcePage, LatestEpisode: 6, NextAirsAt: at, CountdownPresent: true}, AnchorSet},
		{"present but unreadable", Show{Source: SourcePage, CountdownPresent: true, Status: "Ongoing"}, AnchorKeep},
		{"api backup has no countdown", Show{Source: SourceAPI}, AnchorKeep},
		{"finished with no countdown", Show{Source: SourcePage, Status: "Finished"}, AnchorKeep},
		{"clean page, no countdown, ongoing", Show{Source: SourcePage, Status: "Ongoing"}, AnchorClear},
	}
	for _, c := range cases {
		if got := c.sh.AnchorAction(); got != c.want {
			t.Errorf("%s: AnchorAction = %v, want %v", c.name, got, c.want)
		}
	}
}

// TestFetchShowResilientFallsBackToAPI: a page failure falls through to the
// JSON API, and the result is marked as the API source so it can never clear
// the anchor.
func TestFetchShowResilientFallsBackToAPI(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/anime/overgeared":
			http.Error(w, "boom", http.StatusInternalServerError)
		case "/api/v3/anime/overgeared":
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{
				"title":"OVERGEARED","preferredTitle":"OVERGEARED","route":"overgeared",
				"episodes":12,"status":"Ongoing",
				"imageVersionRoute":"anime/jpg/default/overgeared-abc.jpg",
				"mediaTypes":[{"name":"TV"}],"season":{"title":"Fall 2026"},
				"names":{"native":"テムパル"}
			}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()
	defer PinShowURL(ts.URL)()

	sh, err := FetchShowResilient(nil, "overgeared")
	if err != nil {
		t.Fatalf("FetchShowResilient: %v", err)
	}
	if sh.Source != SourceAPI {
		t.Errorf("Source = %q, want %q", sh.Source, SourceAPI)
	}
	if sh.Title != "OVERGEARED" || sh.Episodes != 12 || sh.Type != "TV" || sh.Season != "Fall 2026" {
		t.Errorf("api mapping incomplete: %+v", sh)
	}
	if sh.AnchorAction() != AnchorKeep {
		t.Error("an API record must keep the cached anchor, never clear it")
	}
}

// TestFetchShowResilientNotFoundNotRetried: a 404 from the page is evidence,
// so the API must not be consulted.
func TestFetchShowResilientNotFoundNotRetried(t *testing.T) {
	apiHit := false
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			apiHit = true
			http.NotFound(w, r)
			return
		}
		http.NotFound(w, r)
	}))
	defer ts.Close()
	defer PinShowURL(ts.URL)()

	_, err := FetchShowResilient(nil, "nope")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	if apiHit {
		t.Error("the API must not be consulted for a 404")
	}
}

// TestParseShowSequels: only tiles labelled Sequel count, and the name comes
// from the tile. Markup as on a real page with several relations.
func TestParseShowSequels(t *testing.T) {
	const related = `<section id="related-anime-container" class="section-content">
<div class="relation-type-container">
  <a href="/anime/one-punch-man-season-2" class="relation-tile">
    <div class="relation-text prequels-text">Prequel</div>
    <div class="related-anime-content"><img title="One Punch Man 2">
      <span class="related-anime-title">One Punch Man 2</span></div></a>
</div>
<div class="relation-type-container">
  <a href="/anime/one-punch-man-3-part-2" class="relation-tile">
    <div class="relation-text sequels-text">Sequel</div>
    <div class="related-anime-content"><img title="One Punch Man 3 Part 2">
      <span class="related-anime-title">One Punch Man 3 &#34;Part 2&#34;</span></div></a>
</div>
<div class="relation-type-container">
  <a href="/anime/one-punch-man-3-specials" class="relation-tile">
    <div class="relation-text side-stories-text">Side Story</div>
    <div class="related-anime-content">
      <span class="related-anime-title">One-Punch Man 3 Specials</span></div></a>
</div></section>`
	sh, err := ParseShow(strings.NewReader(
		`<html><head><title>One Punch Man 3 | AnimeSchedule</title></head><body>`+related+`</body></html>`), "one-punch-man-3")
	if err != nil {
		t.Fatal(err)
	}
	if len(sh.Sequels) != 1 || sh.Sequels[0] != (Related{Slug: "one-punch-man-3-part-2", Title: `One Punch Man 3 "Part 2"`}) {
		t.Errorf("Sequels = %+v, want only the sequel", sh.Sequels)
	}
}
