package accounts

import (
	"database/sql"
	"errors"
)

type Permissions struct {
	Upload   bool `json:"upload"`
	Download bool `json:"download"`
	Stream   bool `json:"stream"`
	Delete   bool `json:"delete"`
}
type Routing struct {
	Storage  int64                 `json:"storage"`
	Main     int64                 `json:"main"`
	Revision int64                 `json:"revision"`
	Roles    map[int64]Permissions `json:"roles"`
}

// Migrate the original fixed pair once. Leave legacy settings and all file
// indexes in place, even when a previous installation used two channels.
func (db *DB) Routing() (Routing, error) {
	r := Routing{Roles: make(map[int64]Permissions)}
	err := db.QueryRow("SELECT channel_id,main_account,revision FROM storage WHERE singleton=1").Scan(&r.Storage, &r.Main, &r.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		legacy, err := db.Settings()
		if err != nil {
			return r, err
		}
		users, err := db.List()
		if err != nil {
			return r, err
		}
		r.Storage = legacy.Source
		if len(users) > 0 {
			r.Main = users[0].ID
		}
		if r.Storage != 0 {
			for _, a := range users {
				r.Roles[a.ID] = Permissions{Upload: true, Download: true, Stream: true, Delete: true}
			}
		}
		r.Revision = 1
		return r, db.SaveRouting(r)
	}
	if err != nil {
		return r, err
	}
	rows, err := db.Query("SELECT account_id,upload,download,stream,can_delete FROM account_roles")
	if err != nil {
		return r, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var p Permissions
		if err = rows.Scan(&id, &p.Upload, &p.Download, &p.Stream, &p.Delete); err != nil {
			return r, err
		}
		r.Roles[id] = p
	}
	return r, rows.Err()
}
func (db *DB) SaveRouting(r Routing) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT OR REPLACE INTO storage SELECT 1,?,?,? WHERE ?=0 OR EXISTS(SELECT id FROM accounts WHERE id=?)`, r.Storage, r.Main, r.Revision, r.Main, r.Main)
	if err != nil {
		return err
	}
	if err = requireOne(res); err != nil {
		return err
	}
	if _, err = tx.Exec("DELETE FROM account_roles"); err != nil {
		return err
	}
	for id, p := range r.Roles {
		res, err = tx.Exec("INSERT INTO account_roles SELECT id,?,?,?,? FROM accounts WHERE id=?", p.Upload, p.Download, p.Stream, p.Delete, id)
		if err != nil {
			return err
		}
		if err = requireOne(res); err != nil {
			return err
		}
	}
	return tx.Commit()
}
