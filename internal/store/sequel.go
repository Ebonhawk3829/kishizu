package store

import (
	"database/sql"
	"errors"
)

// ShowBySlug finds the show tracked under an animeschedule slug. Nil when
// there is none.
func (s *Store) ShowBySlug(slug string) (*Show, error) {
	var id int64
	err := s.db.QueryRow(`SELECT id FROM show WHERE slug = ?`, slug).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return s.GetShow(id)
}

// ClaimSequelAlert records that the user is being told about a sequel, and
// reports whether this caller is the one to do it. False means it has been
// mentioned before.
//
// Claimed before sending rather than recorded after: the daily refresh and a
// watch signal can check the same show at the same moment.
func (s *Store) ClaimSequelAlert(slug string) (bool, error) {
	res, err := s.db.Exec(`INSERT OR IGNORE INTO sequel_alert (slug) VALUES (?)`, slug)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// ReleaseSequelAlert undoes a claim whose alert was not sent, so the next
// check tries again.
func (s *Store) ReleaseSequelAlert(slug string) error {
	_, err := s.db.Exec(`DELETE FROM sequel_alert WHERE slug = ?`, slug)
	return err
}
