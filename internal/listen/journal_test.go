package listen

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Ebonhawk3829/kishizu/internal/nyaa"
)

func rssOf(titles ...string) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0"?><rss xmlns:nyaa="https://nyaa.si/xmlns/nyaa"><channel>`)
	for i, t := range titles {
		fmt.Fprintf(&b, `<item><title>%s</title><pubDate>%s</pubDate><nyaa:infoHash>h%d</nyaa:infoHash><nyaa:seeders>5</nyaa:seeders></item>`,
			t, time.Now().UTC().Format(time.RFC1123Z), i)
	}
	b.WriteString(`</channel></rss>`)
	return b.String()
}

// TestJournalRecordsWhy: every query, every release and the final outcome are
// kept, so "why didn't it download?" is answered from the record.
func TestJournalRecordsWhy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, rssOf(
			"[ToonsHub] Tomb Raider King S01E09 1080p WEB-DL",
			"[ToonsHub] Tomb Raider King S01E09 480p WEB-DL",
			"[Other] Something Else - 03 [1080p]",
		))
	}))
	defer srv.Close()

	st := testStore(t)
	sh, _ := st.CreateShow("Tomb Raider King", []string{"Tomb Raider King"})
	_ = st.SetGroupOffset(sh.ID, "ToonsHub", 0, "training")
	ix := nyaa.New(nyaa.Indexer{Base: srv.URL, Category: "1_2"})
	l := New(st, ix)

	ds, err := l.PollShow(context.Background(), sh)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range l.FilterPreferences(ds) {
		if err := l.MarkGrabbed(d); err != nil {
			t.Fatal(err)
		}
	}
	// A second poll must not overwrite what was done with the grabbed one.
	if _, err := l.PollShow(context.Background(), sh); err != nil {
		t.Fatal(err)
	}

	es, err := st.JournalFor(sh.ID)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, e := range es {
		got[e.Kind+"|"+e.Title+e.Subject] = e.Outcome + ": " + e.Detail
	}
	want := map[string]string{
		"search|Tomb Raider King":                                   ": 3 results",
		"release|[ToonsHub] Tomb Raider King S01E09 1080p WEB-DLh0": "downloaded: ",
		"release|[Other] Something Else - 03 [1080p]h2":             "skip: not this show",
	}
	for k, prefix := range want {
		if !strings.HasPrefix(got[k], prefix) {
			t.Errorf("%s = %q, want prefix %q\nall: %v", k, got[k], prefix, got)
		}
	}
	if v := got["release|[ToonsHub] Tomb Raider King S01E09 480p WEB-DLh1"]; !strings.HasPrefix(v, "skip:") {
		t.Errorf("480p line = %q, want a skip with its reason", v)
	}

	// Seven days on, the record is gone.
	n, err := st.PruneJournal(time.Now().Add(8 * 24 * time.Hour))
	if err != nil || n == 0 {
		t.Fatalf("prune: %d %v", n, err)
	}
	if es, _ := st.JournalFor(sh.ID); len(es) != 0 {
		t.Errorf("%d entries survived the prune", len(es))
	}
}
