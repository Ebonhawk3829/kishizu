package store

import "errors"

// ErrNamed is returned when a show can no longer be renamed.
var ErrNamed = errors.New("this show already has episodes, and their folder is named after it")

// started matches a show that something has been downloaded for. Its staging
// and library folders carry its name from then on, so renaming it would leave
// those files where kishizu no longer looks. Episodes only marked as watched
// have no files, and do not count.
const started = `EXISTS (SELECT 1 FROM episode WHERE show_id = show.id AND (
	state IN ('downloading', 'downloaded', 'missing')
	OR COALESCE(infohash, '') <> '' OR COALESCE(file_path, '') <> ''))`

// CanRename reports whether the show can still be renamed.
func (s *Store) CanRename(showID int64) (bool, error) {
	var ok bool
	err := s.db.QueryRow(`SELECT NOT `+started+` FROM show WHERE id = ?`, showID).Scan(&ok)
	return ok, err
}

// RenameShow changes what a show is called. The old name stays as one of the
// names it is searched and matched by.
func (s *Store) RenameShow(showID int64, name string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`INSERT OR IGNORE INTO alias (show_id, name) SELECT id, canonical_name FROM show WHERE id = ?`, showID); err != nil {
		return err
	}
	res, err := tx.Exec(`UPDATE show SET canonical_name = ? WHERE id = ? AND NOT `+started, name, showID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrNamed
	}
	return tx.Commit()
}
