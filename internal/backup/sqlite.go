package backup

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Index by physical channel and category, never by the account used to access it.
type sqliteIndex struct {
	db       *sql.DB
	channels map[string]int64
}

func (i *sqliteIndex) put(f File, data []byte) error {
	_, err := i.db.Exec("INSERT OR REPLACE INTO files(channel,category,id,manifest) VALUES(?,?,?,?)", i.channels[f.Channel], f.Channel, f.ID, data)
	return err
}
func (i *sqliteIndex) remove(f File) error {
	_, err := i.db.Exec("DELETE FROM files WHERE channel=? AND category=? AND id=?", i.channels[f.Channel], f.Channel, f.ID)
	return err
}
func OpenSQLite(db *sql.DB, dir string, source, processed int64, store Store, partSize int64) (*Service, error) {
	if partSize <= 0 {
		return nil, ErrInvalid
	}
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS files(channel INTEGER NOT NULL,category TEXT NOT NULL,
 id TEXT NOT NULL,manifest BLOB NOT NULL,PRIMARY KEY(channel,category,id));
 CREATE TABLE IF NOT EXISTS imported_indexes(name TEXT PRIMARY KEY);`)
	if err != nil {
		return nil, err
	}
	idx := &sqliteIndex{db, map[string]int64{"source": source, "processed": processed}}
	s := &Service{index: idx, store: store, partSize: partSize, files: make(map[string]File), busy: make(map[string]bool), readers: make(map[string]int)}
	if source == 0 {
		return s, nil
	}
	if err = idx.importOld(dir, store, partSize); err != nil {
		return nil, err
	}
	rows, err := db.Query(`SELECT category,id,manifest FROM files WHERE
 (channel=? AND category='source') OR (channel=? AND category='processed')`, source, processed)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var data []byte
		var cat, id string
		if err = rows.Scan(&cat, &id, &data); err != nil {
			return nil, err
		}
		var f File
		if json.Unmarshal(data, &f) != nil || f.validate() != nil || cat != f.Channel || id != f.ID {
			return nil, fmt.Errorf("invalid manifest %s", id)
		}
		s.files[f.ID] = f
	}
	return s, rows.Err()
}
func (i *sqliteIndex) importOld(dir string, store Store, partSize int64) error {
	scope := fmt.Sprintf("telegram-%d-%d", i.channels["source"], i.channels["processed"])
	legacy := filepath.Join(dir, scope, "index")
	if _, err := os.Stat(legacy); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	tx, err := i.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec("INSERT OR IGNORE INTO imported_indexes VALUES(?)", scope)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return err
	}
	old, err := Open(legacy, store, partSize)
	if err != nil {
		return err
	}
	for _, f := range old.files {
		data, err := json.Marshal(f)
		if err != nil {
			return err
		}
		if _, err = tx.Exec("INSERT OR IGNORE INTO files(channel,category,id,manifest) VALUES(?,?,?,?)", i.channels[f.Channel], f.Channel, f.ID, data); err != nil {
			return err
		}
	}
	return tx.Commit()
}
