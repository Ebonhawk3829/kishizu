package store

import (
	"path/filepath"
	"testing"
	"time"
)

// TestNextEpisodeRoundTrip: the schedule's next-episode point survives a write
// and read.
func TestNextEpisodeRoundTrip(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer s.Close()

	sh, _ := s.CreateShow("Show", nil)
	airs := time.Date(2026, 9, 13, 0, 0, 0, 0, time.UTC)
	if err := s.SetNextEpisode(sh.ID, 8, airs); err != nil {
		t.Fatal(err)
	}
	// The site fact round-trips verbatim through SiteNextEpisode...
	n, at, err := s.SiteNextEpisode(sh.ID)
	if err != nil {
		t.Fatal(err)
	}
	if n != 8 {
		t.Errorf("n = %d, want 8", n)
	}
	if at == nil || !at.Equal(airs) {
		t.Errorf("at = %v, want %v", at, airs)
	}
	// With nothing downloaded, the effective anchor is ep1: every released
	// episode is owed. Ep1's slot was never published to us, so its hunting
	// window opens when it became owed — now.
	en, eat, err := s.NextEpisode(sh.ID)
	if err != nil {
		t.Fatal(err)
	}
	if en != 1 || eat == nil || eat.Before(time.Now().Add(-time.Minute)) {
		t.Errorf("effective = %d, %v; want 1, ~now (owed from now)", en, eat)
	}
}

// TestNextEpisodeNilWhenUnknown: a show not on the schedule has no point, and
// that must be distinguishable from a zero time.
func TestNextEpisodeNilWhenUnknown(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer s.Close()

	sh, _ := s.CreateShow("Show", nil)
	n, at, err := s.SiteNextEpisode(sh.ID)
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 || at != nil {
		t.Errorf("n = %d, at = %v, want 0, nil", n, at)
	}
}

// TestAnchorFollowsDownloadsNotWatching: the episode kishizu hunts next is the
// first one with no download recorded. Watching has no say: downloaded but
// unwatched episodes are done as far as hunting goes.
func TestAnchorFollowsDownloadsNotWatching(t *testing.T) {
	s := testStore(t)
	sh, _ := s.CreateShow("Show", nil)
	if err := s.SetNextEpisode(sh.ID, 8, time.Date(2026, 9, 13, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	for ep := 1; ep <= 3; ep++ {
		if err := s.UpsertEpisode(sh.ID, ep, "downloading", "h", "t"); err != nil {
			t.Fatal(err)
		}
	}
	n, _, err := s.NextEpisode(sh.ID)
	if err != nil {
		t.Fatal(err)
	}
	if n != 4 {
		t.Errorf("n = %d, want 4 (1-3 downloaded, none watched)", n)
	}
	siteN, _, _ := s.SiteNextEpisode(sh.ID)
	if siteN != 8 {
		t.Errorf("site next = %d, want 8", siteN)
	}
	if !s.Owed(sh.ID, time.Now()) {
		t.Error("eps 4-8 have aired with no download: owed")
	}
}

// TestStartEpisodeFloorsOwed: "start at episode N" means nothing before N is
// owed.
func TestStartEpisodeFloorsOwed(t *testing.T) {
	s := testStore(t)
	sh, _ := s.CreateShow("Show", nil)
	if err := s.SetNextEpisode(sh.ID, 6, time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := s.SetStartEpisode(sh.ID, 6); err != nil {
		t.Fatal(err)
	}
	if n := s.NextOwed(sh.ID); n != 6 {
		t.Errorf("NextOwed = %d, want 6", n)
	}
	if err := s.UpsertEpisode(sh.ID, 6, "downloading", "h", "t"); err != nil {
		t.Fatal(err)
	}
	if s.Owed(sh.ID, time.Now()) {
		t.Error("ep6 is the only released episode from the start: nothing owed")
	}
}

// TestWatchGateHiatusNoPhantomDates: the site skipped a week (ep3 airs three
// weeks after ep2). With ep2 watched, the effective anchor is ep3 at its real
// published time — no projection invents an intermediate date.
func TestWatchGateHiatusNoPhantomDates(t *testing.T) {
	s := testStore(t)
	sh, _ := s.CreateShow("Show", nil)
	ep2 := time.Date(2026, 10, 4, 0, 0, 0, 0, time.UTC)
	ep3 := time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC)
	// The refresh saw ep2 when it was next, then ep3 after the skip.
	if err := s.SetNextEpisode(sh.ID, 2, ep2); err != nil {
		t.Fatal(err)
	}
	if err := s.SetNextEpisode(sh.ID, 3, ep3); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MarkWatchedUpTo(sh.ID, 2, false); err != nil {
		t.Fatal(err)
	}
	n, at, err := s.NextEpisode(sh.ID)
	if err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Errorf("n = %d, want 3", n)
	}
	if at == nil || !at.Equal(ep3) {
		t.Errorf("at = %v, want %v (the real published slot, not a projection)", at, ep3)
	}
}

// TestBackfillWindowOpensWhenOwed: ep2 aired 30 days ago and has no
// download. When it becomes the episode kishizu hunts, its window opens then,
// not 30 days ago, so it hunts at full rate instead of reading as
// "no release found" before anyone looked.
func TestBackfillWindowOpensWhenOwed(t *testing.T) {
	s := testStore(t)
	sh, _ := s.CreateShow("Show", nil)
	ep2 := time.Now().AddDate(0, 0, -30)
	if err := s.SetNextEpisode(sh.ID, 2, ep2); err != nil {
		t.Fatal(err)
	}
	if err := s.SetNextEpisode(sh.ID, 8, time.Now().Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertEpisode(sh.ID, 1, "downloading", "h", "t"); err != nil {
		t.Fatal(err)
	}
	if err := s.MaterialiseAnchorEpisode(sh.ID); err != nil {
		t.Fatal(err)
	}
	n, at, err := s.NextEpisode(sh.ID)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Errorf("n = %d, want 2", n)
	}
	if at == nil || at.Before(time.Now().Add(-time.Minute)) {
		t.Errorf("at = %v, want ~now (owed from now), not the stale air date %v", at, ep2)
	}
}

// TestCatchUpWindowClosesEventually: the exposure-bounded window still
// closes. 72 hours after exposure with nothing grabbed, the episode reads as
// no release found and drops to the slow safety-net poll — the same honest
// end state as any other dead window.
func TestCatchUpWindowClosesEventually(t *testing.T) {
	s := testStore(t)
	sh, _ := s.CreateShow("Show", nil)
	if err := s.SetNextEpisode(sh.ID, 2, time.Now().AddDate(0, 0, -30)); err != nil {
		t.Fatal(err)
	}
	if err := s.SetNextEpisode(sh.ID, 8, time.Now().Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MarkWatchedUpTo(sh.ID, 1, false); err != nil {
		t.Fatal(err)
	}
	// Simulate the window closing: backdate the exposure stamp.
	if _, err := s.db.Exec(`UPDATE episode SET exposed_at = datetime('now', '-73 hours')
		WHERE show_id = ? AND number = 2`, sh.ID); err != nil {
		t.Fatal(err)
	}
	_, at, err := s.NextEpisode(sh.ID)
	if err != nil {
		t.Fatal(err)
	}
	if at == nil {
		t.Fatal("at = nil, want the backdated exposure")
	}
	// The effective time is 73h old: past the 72h window. StateOf turns that
	// into no-release-found; here we assert the store hands over the right
	// time for it to do so.
	if at.After(time.Now().Add(-72 * time.Hour)) {
		t.Errorf("at = %v, want older than the 72h window", at)
	}
}

// TestMidSeasonAddHuntsFromNow: the site is at ep8, nothing is downloaded
// and ep1's slot was never cached (the show was added mid-season). Ep1 is
// owed from the moment the show was added, so it hunts now.
func TestMidSeasonAddHuntsFromNow(t *testing.T) {
	s := testStore(t)
	sh, _ := s.CreateShow("Show", nil)
	if err := s.SetNextEpisode(sh.ID, 8, time.Now().Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	n, at, err := s.NextEpisode(sh.ID)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("n = %d, want 1", n)
	}
	if at == nil || at.Before(time.Now().Add(-time.Minute)) {
		t.Errorf("at = %v, want ~now", at)
	}
}
