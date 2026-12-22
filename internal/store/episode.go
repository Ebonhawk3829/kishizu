package store

import (
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/Ebonhawk3829/kishizu/internal/episode"
)

// baseName extracts the filename from a path that may come from any OS.
//
// filepath.Base is not enough: the server runs on Linux and the watch signal
// arrives from the user's PC, which may send Windows paths whose separator is
// a backslash. Splitting on both keeps matching independent of where the file
// is mounted.
func baseName(path string) string {
	if i := strings.LastIndexAny(path, `/\`); i >= 0 {
		return path[i+1:]
	}
	return path
}

// Episode is one (show, local episode number) pair and its lifecycle position.
type Episode struct {
	ShowID       int64
	Number       int
	State        episode.State
	InfoHash     string
	ReleaseTitle string
	FilePath     string
	DownloadedAt *time.Time
	WatchedAt    *time.Time
}

// GetEpisode loads an episode. Returns (nil, nil) when it does not exist yet,
// which is the normal case for an episode we have never seen.
func (s *Store) GetEpisode(showID int64, number int) (*Episode, error) {
	row := s.db.QueryRow(`SELECT show_id, number, state, infohash, release_title,
		file_path, downloaded_at, watched_at FROM episode WHERE show_id = ? AND number = ?`,
		showID, number)

	var e Episode
	var state, hash, title, path sql.NullString
	var dl, watched sql.NullString
	err := row.Scan(&e.ShowID, &e.Number, &state, &hash, &title, &path, &dl, &watched)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	e.State = episode.ParseState(state.String)
	e.InfoHash = hash.String
	e.ReleaseTitle = title.String
	e.FilePath = path.String
	e.DownloadedAt = parseTime(dl)
	e.WatchedAt = parseTime(watched)
	return &e, nil
}

// UpsertEpisode creates the episode if absent, otherwise advances its state.
//
// The latch is enforced here rather than at the call site: it is not possible to
// move an episode backwards through the lifecycle, so a deleted episode cannot
// be resurrected by a late release. See episode.State.Advance.
func (s *Store) UpsertEpisode(showID int64, number int, next episode.State, infohash, releaseTitle string) error {
	existing, err := s.GetEpisode(showID, number)
	if err != nil {
		return err
	}

	if existing == nil {
		// downloaded_at is stamped on insert for every state. For "downloaded"
		// it is the completion time; for "downloading" it is the grab time,
		// which is what the stall check measures from. An episode with no
		// timestamp cannot be measured, so stamping on insert is what makes
		// stall detection possible at all.
		_, err := s.db.Exec(`INSERT INTO episode (show_id, number, state, infohash, release_title, downloaded_at)
			VALUES (?, ?, ?, ?, ?, datetime('now'))`, showID, number, string(next), infohash, releaseTitle)
		return err
	}

	advanced, ok := existing.State.Advance(next)
	if !ok {
		// Refusing is correct, not an error: a repeated or backwards event
		// should not fail the caller.
		return nil
	}
	// Keep the first torrent while an episode is downloading.
	//
	// Advance() allows Downloading -> Downloading, which would overwrite the
	// infohash with a second release for the same episode. The episode then
	// points at the newer torrent while the older one is still going, and
	// neither reconciles cleanly — the first is orphaned and the episode
	// never leaves "downloading". A better release is only an upgrade once
	// the episode is live, not mid-download.
	if existing.State == episode.Downloading && next == episode.Downloading &&
		existing.InfoHash != "" && infohash != "" && existing.InfoHash != infohash {
		return nil
	}

	q := `UPDATE episode SET state = ?`
	args := []any{string(advanced)}

	switch advanced {
	case episode.Downloaded:
		q += `, downloaded_at = datetime('now')`
	case episode.Watched:
		q += `, watched_at = datetime('now')`
	case episode.Deleted:
		// Clear the path: the file is gone, and the UI must not show a file
		// that no longer exists.
		q += `, file_path = NULL`
	}
	if infohash != "" {
		q += `, infohash = ?`
		args = append(args, infohash)
	}
	if releaseTitle != "" {
		q += `, release_title = ?`
		args = append(args, releaseTitle)
	}
	q += ` WHERE show_id = ? AND number = ?`
	args = append(args, showID, number)

	_, err = s.db.Exec(q, args...)
	return err
}

// MarkWatchedUpTo latches episodes 1..n as watched.
//
// For a first run of a newly added show: the user has already seen earlier
// episodes, and marking them keeps the listener from grabbing them again.
// Watched is terminal, so those episodes are never grabbed.
//
// By default it skips episodes that are downloading: re-latching something
// genuinely in flight is surprising. But a download can get stuck — no
// seeders, or a torrent that never completes — and then the user cannot
// record that they watched the episode some other way. force overrides the
// in-flight guard for exactly that case. Terminal states are never
// overridden, with or without force.
func (s *Store) MarkWatchedUpTo(showID int64, n int, force bool) (int, error) {
	if n < 1 {
		return 0, nil
	}
	// Latch by STATE, not by row existence. A row in "wanted" is not progress:
	// only episodes that are downloading or further along are already handled,
	// and re-latching those is what this must skip.
	rows, err := s.db.Query(`SELECT number, state FROM episode WHERE show_id = ? AND number <= ?`, showID, n)
	if err != nil {
		return 0, err
	}
	state := map[int]episode.State{}
	for rows.Next() {
		var num int
		var st string
		if err := rows.Scan(&num, &st); err != nil {
			_ = rows.Close()
			return 0, err
		}
		state[num] = episode.ParseState(st)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}

	marked := 0
	for i := 1; i <= n; i++ {
		// Skip only what is in flight or already consumed. An episode on disk
		// ("downloaded") is exactly what "watched up to" is meant to clear.
		if cur, ok := state[i]; ok && (cur.Terminal() || (cur == episode.Downloading && !force)) {
			continue
		}
		if err := s.UpsertEpisode(showID, i, episode.Watched, "", ""); err != nil {
			return marked, err
		}
		marked++
	}
	// Watching decides deletion only. It does not move what is hunted, so
	// there is nothing else to update here.
	return marked, nil
}

// SetEpisodeState forces an episode into a state, bypassing the latch.
//
// Used for manual correction: an episode the user obtained outside kishizu
// should read as "downloaded" even though the tool never fetched it. The latch
// cannot express that, because it only moves forward through the lifecycle.
//
// Callers are responsible for refusing terminal rewinds; this writes what it
// is told.
func (s *Store) SetEpisodeState(showID int64, number int, next episode.State) error {
	existing, err := s.GetEpisode(showID, number)
	if err != nil {
		return err
	}
	if existing == nil {
		_, err := s.db.Exec(`INSERT INTO episode (show_id, number, state)
			VALUES (?, ?, ?)`, showID, number, string(next))
		return err
	}
	q := `UPDATE episode SET state = ?`
	args := []any{string(next)}
	switch next {
	case episode.Downloaded:
		q += `, downloaded_at = datetime('now')`
	case episode.Watched:
		q += `, watched_at = datetime('now')`
	case episode.Deleted:
		q += `, file_path = NULL`
	}
	q += ` WHERE show_id = ? AND number = ?`
	args = append(args, showID, number)
	_, err = s.db.Exec(q, args...)
	return err
}

// FinaliseEpisode records a completed download in one transaction: the state
// advances to downloaded AND the file path is written together, so a crash
// between the two can never leave an episode marked downloaded with no path
// (invisible to the missing-file check) or a path with no state.
func (s *Store) FinaliseEpisode(showID int64, number int, path string) error {
	// Read before the transaction: the pool holds one connection, so a query
	// inside the transaction would wait on itself forever.
	existing, err := s.GetEpisode(showID, number)
	if err != nil {
		return err
	}
	// The latch still applies: a watched episode is not resurrected by a late
	// finalise.
	if existing != nil && existing.State.Terminal() {
		return nil
	}

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if existing == nil {
		if _, err := tx.Exec(`INSERT INTO episode (show_id, number, state, file_path, downloaded_at)
			VALUES (?, ?, 'downloaded', ?, datetime('now'))`, showID, number, path); err != nil {
			return err
		}
	} else {
		if _, err := tx.Exec(`UPDATE episode SET state = 'downloaded', file_path = ?,
			downloaded_at = datetime('now') WHERE show_id = ? AND number = ?`,
			path, showID, number); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// SetFilePath records where an episode landed on disk.
func (s *Store) SetFilePath(showID int64, number int, path string) error {
	_, err := s.db.Exec(`UPDATE episode SET file_path = ? WHERE show_id = ? AND number = ?`,
		path, showID, number)
	return err
}

// Unlatch resets an episode to wanted, so the user can deliberately
// re-download something they already watched, deleted, or lost.
//
// This is the ONLY way an episode leaves a terminal state, and it is always
// user-initiated. Automatic paths must never call it.
//
// Missing episodes can also be unlatched: they are not terminal, but the user
// asking for a re-grab is exactly the "accident, redownload" case.
func (s *Store) Unlatch(showID int64, number int) error {
	e, err := s.GetEpisode(showID, number)
	if err != nil {
		return err
	}
	if e == nil {
		return fmt.Errorf("episode %d not found for show %d", number, showID)
	}
	// Downloaded counts as needing a reset, not "already grabbable": the
	// listener only grabs episodes in `wanted` (see MayAutoGrab), so leaving a
	// downloaded episode alone means a re-grab does nothing. This is the
	// "wrong release" path — the user has the file and wants a different one.
	//
	// Downloading counts too: a dead swarm never finishes, and this is the only
	// way to go and find another copy.
	//
	// Wanted is already grabbable, and blocked is the user's standing "never",
	// so those are left alone.
	if e.State == episode.Wanted || e.State == episode.Blocked {
		return nil
	}
	// Stamped as exposed now, so the re-grab gets a full hunting window even
	// when the episode aired long ago.
	_, err = s.db.Exec(`UPDATE episode SET state = ?, file_path = NULL, infohash = NULL,
		release_title = NULL, downloaded_at = NULL, watched_at = NULL, exposed_at = datetime('now')
		WHERE show_id = ? AND number = ?`, string(episode.Wanted), showID, number)
	return err
}

// NextOwed returns the first episode, from the show's start episode on, with
// no download recorded: no row, or a row still wanted. This is what kishizu
// hunts next. Downloading, downloaded, missing, watched and deleted all mean a
// download was recorded; blocked means the user settled it.
//
// It is not capped at what has aired; callers compare it with Released.
func (s *Store) NextOwed(showID int64) int {
	next := s.startEpisode(showID)
	eps, err := s.EpisodesForShow(showID)
	if err != nil {
		return next
	}
	settled := map[int]bool{}
	for _, ep := range eps {
		if ep.State != episode.Wanted {
			settled[ep.Number] = true
		}
	}
	for settled[next] {
		next++
	}
	return next
}

// NextUnwatched returns the episode after the highest one the user has
// consumed. Max-based, not sequential: a gap in watched history is almost
// always a failed watch signal, not genuinely out-of-order viewing, and
// hunting the gap grabs an episode the user has already seen.
//
// The show's start-episode floor is applied here (see SetStartEpisode): a show
// added mid-season with "start at the next episode" has consumed nothing, but
// everything before its floor is treated as behind it, so the gate never
// reaches back into the backlog the user chose to skip. Every consumer of
// progress — the cycle, training's hint, the exposure stamp, the card's "next"
// — then agrees without each re-deriving the floor.
func (s *Store) NextUnwatched(showID int64) int {
	eps, err := s.EpisodesForShow(showID)
	if err != nil {
		return s.startEpisode(showID)
	}
	next := 1
	for _, ep := range eps {
		if ep.Number >= next && (ep.State == episode.Watched || ep.State == episode.Deleted) {
			next = ep.Number + 1
		}
	}
	if floor := s.startEpisode(showID); floor > next {
		next = floor
	}
	return next
}

// EpisodesForShow returns every episode row for a show, ordered by number.
func (s *Store) EpisodesForShow(showID int64) ([]*Episode, error) {
	rows, err := s.db.Query(`SELECT show_id, number, state, infohash, release_title,
		file_path, downloaded_at, watched_at FROM episode WHERE show_id = ? ORDER BY number`, showID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []*Episode
	for rows.Next() {
		var e Episode
		var state, hash, title, path sql.NullString
		var dl, watched sql.NullString
		if err := rows.Scan(&e.ShowID, &e.Number, &state, &hash, &title, &path, &dl, &watched); err != nil {
			return nil, err
		}
		e.State = episode.ParseState(state.String)
		e.InfoHash = hash.String
		e.ReleaseTitle = title.String
		e.FilePath = path.String
		e.DownloadedAt = parseTime(dl)
		e.WatchedAt = parseTime(watched)
		out = append(out, &e)
	}
	return out, rows.Err()
}

// FindByFileName resolves a filename to the episode that owns it, by exact
// match on the base name of the stored path.
//
// This is the watch signal's primary path, and it is exact: kishizu named
// the file itself when the download completed, so the name is known — there
// is nothing to infer, and a wrong guess deletes a file the user may still
// want.
//
// Comparison is on base name only, because the path the player sees on the
// user's machine differs from the path the server stored: the file may have
// been moved or synced, and the two machines may mount it differently.
func (s *Store) FindByFileName(name string) (*Episode, error) {
	if name == "" {
		return nil, nil
	}
	rows, err := s.db.Query(`SELECT show_id, number, state, infohash, release_title,
		file_path, downloaded_at, watched_at FROM episode
		WHERE file_path IS NOT NULL AND file_path != ''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var e Episode
		var state, hash, title, path sql.NullString
		var dl, watched sql.NullString
		if err := rows.Scan(&e.ShowID, &e.Number, &state, &hash, &title, &path, &dl, &watched); err != nil {
			return nil, err
		}
		if baseName(path.String) != name {
			continue
		}
		e.State = episode.ParseState(state.String)
		e.InfoHash = hash.String
		e.ReleaseTitle = title.String
		e.FilePath = path.String
		e.DownloadedAt = parseTime(dl)
		e.WatchedAt = parseTime(watched)
		return &e, nil
	}
	return nil, rows.Err()
}
