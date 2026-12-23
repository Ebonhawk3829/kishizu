package main

import (
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/Ebonhawk3829/kishizu/internal/names"
	"github.com/Ebonhawk3829/kishizu/internal/notify"
	"github.com/Ebonhawk3829/kishizu/internal/schedule"
	"github.com/Ebonhawk3829/kishizu/internal/store"
)

// sequelAlerter tells the user when a season they have completed has a sequel
// listed, with a button that adds it.
type sequelAlerter struct {
	st *store.Store
	n  notify.Notifier
	// publicURL is where the user's phone reaches kishizu. Empty leaves the
	// button out.
	publicURL string
}

// check runs on every read of a show's page, so a sequel announced weeks after
// the season ended is still caught while the show is in the list. It costs
// nothing until the season is complete, and nothing again once each sequel has
// been mentioned.
//
// Complete means what it means on the dashboard: finished airing, and every
// episode grabbed.
func (a sequelAlerter) check(sh *store.Show, info *schedule.Show) {
	if a.n == nil || !info.Finished() || a.st.Owed(sh.ID, time.Now()) {
		return
	}
	for _, rel := range info.Sequels {
		if err := a.alert(sh, rel); err != nil {
			log.Printf("sequel: %s: %s: %v (will retry)", sh.CanonicalName, rel.Slug, err)
		}
	}
}

func (a sequelAlerter) alert(sh *store.Show, rel schedule.Related) (err error) {
	claimed, err := a.st.ClaimSequelAlert(rel.Slug)
	if err != nil || !claimed {
		return err
	}
	defer func() {
		if err != nil {
			if rerr := a.st.ReleaseSequelAlert(rel.Slug); rerr != nil {
				log.Printf("sequel: %s: %v", rel.Slug, rerr)
			}
		}
	}()

	// Already added: nothing to say. The claim stays, so deleting the sequel
	// later is not answered with a suggestion to add it back.
	have, err := a.st.ShowBySlug(rel.Slug)
	if err != nil || have != nil {
		return err
	}

	sequel, err := schedule.FetchShowResilient(nil, rel.Slug)
	if err != nil {
		return err
	}
	m, err := sequelMessage(sh, rel, sequel, a.publicURL, time.Now())
	if err != nil {
		return err
	}
	if err := a.n.SendMessage(m); err != nil {
		return fmt.Errorf("%s: %w", a.n.Name(), err)
	}
	log.Printf("sequel: told the user about %s", rel.Slug)
	return nil
}

func sequelMessage(sh *store.Show, rel schedule.Related, sequel *schedule.Show, publicURL string, now time.Time) (notify.Message, error) {
	name := sequel.Title
	if name == "" {
		name = rel.Title
	}
	if name == "" {
		name = rel.Slug
	}
	body := displayName(sh.CanonicalName) + " is complete."
	switch {
	case sequel.Finished():
		body += " The sequel has already finished airing."
	case strings.EqualFold(strings.TrimSpace(sequel.Status), "Ongoing"):
		body += " The sequel is already airing."
	case sequel.AirsAt.After(now):
		body += " The sequel airs " + sequel.AirsAt.Local().Format("2 Jan 2006") + "."
	}

	page := schedule.ShowURL(rel.Slug)
	m := notify.Message{
		Title:    "Sequel listed: " + displayName(name),
		Body:     body,
		Priority: notify.PriorityDefault,
		Link:     page,
	}
	if publicURL != "" {
		add, err := json.Marshal(map[string]string{"name": page})
		if err != nil {
			return m, err
		}
		m.Button = &notify.Button{
			Label: "Add to Kishizu",
			URL:   strings.TrimRight(publicURL, "/") + "/api/shows",
			JSON:  string(add),
		}
	}
	return m, nil
}

// displayName is a show's name fit for one line: without the site's title
// suffix that older rows still carry, and on a single line, since a line break
// cannot be sent in a notification title.
func displayName(name string) string {
	if c := names.Clean(name); len(c) > 0 {
		name = c[0]
	}
	return strings.Join(strings.Fields(name), " ")
}
