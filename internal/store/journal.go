package store

import (
	"database/sql"
	"time"
)

// JournalRetention is how long the decision record is kept.
const JournalRetention = 7 * 24 * time.Hour

// JournalFound is the record's line saying how many releases the last search
// found for a show. The card reads it: a show none of whose names find
// anything once it is airing says so.
const JournalFound = "found on Nyaa"

// JournalEntry is one line of the decision record.
type JournalEntry struct {
	ShowID  int64
	Kind    string
	Subject string
	Title   string
	Episode int
	Outcome string
	Detail  string
	Times   int
	FirstAt time.Time
	LastAt  time.Time
}

// Journal records one observation, folding repeats into the existing row.
//
// Best-effort by design: the record is for explaining decisions after the
// fact, and a failure to write it must never stop a decision being made, so
// the error is returned for logging only.
func (s *Store) Journal(showID int64, kind, subject, title string, episode int, outcome, detail string) error {
	_, err := s.db.Exec(`INSERT INTO journal (show_id, kind, subject, title, episode, outcome, detail)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(show_id, kind, subject) DO UPDATE SET
			title = excluded.title, episode = excluded.episode,
			outcome = excluded.outcome, detail = excluded.detail,
			times = times + 1, last_at = datetime('now')`,
		showID, kind, subject, nullIfEmpty(title), episode, nullIfEmpty(outcome), nullIfEmpty(detail))
	return err
}

// PruneJournal drops entries not touched within the retention window.
func (s *Store) PruneJournal(now time.Time) (int64, error) {
	cut := now.Add(-JournalRetention).UTC().Format("2006-01-02 15:04:05")
	res, err := s.db.Exec(`DELETE FROM journal WHERE last_at < ?`, cut)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// JournalFor returns a show's record, newest first. showID 0 returns every
// show's.
func (s *Store) JournalFor(showID int64) ([]JournalEntry, error) {
	q := `SELECT show_id, kind, subject, title, episode, outcome, detail, times, first_at, last_at
		FROM journal`
	var args []any
	if showID != 0 {
		q += ` WHERE show_id = ?`
		args = append(args, showID)
	}
	q += ` ORDER BY last_at DESC, kind, subject`
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []JournalEntry
	for rows.Next() {
		var e JournalEntry
		var title, outcome, detail, first, last sql.NullString
		var ep sql.NullInt64
		if err := rows.Scan(&e.ShowID, &e.Kind, &e.Subject, &title, &ep, &outcome, &detail, &e.Times, &first, &last); err != nil {
			return nil, err
		}
		e.Title, e.Outcome, e.Detail = title.String, outcome.String, detail.String
		e.Episode = int(ep.Int64)
		e.FirstAt, e.LastAt = derefTime(parseTime(first)), derefTime(parseTime(last))
		out = append(out, e)
	}
	return out, rows.Err()
}

// JournalEntryFor returns one entry, or nil when there is none.
func (s *Store) JournalEntryFor(showID int64, kind, subject string) *JournalEntry {
	var e JournalEntry
	var title, outcome, detail, first, last sql.NullString
	var ep sql.NullInt64
	err := s.db.QueryRow(`SELECT show_id, kind, subject, title, episode, outcome, detail, times, first_at, last_at
		FROM journal WHERE show_id = ? AND kind = ? AND subject = ?`, showID, kind, subject).
		Scan(&e.ShowID, &e.Kind, &e.Subject, &title, &ep, &outcome, &detail, &e.Times, &first, &last)
	if err != nil {
		return nil
	}
	e.Title, e.Outcome, e.Detail = title.String, outcome.String, detail.String
	e.Episode = int(ep.Int64)
	e.FirstAt, e.LastAt = derefTime(parseTime(first)), derefTime(parseTime(last))
	return &e
}
