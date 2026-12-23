// Package accounts stores Telegram identities, sessions and the worker's routing settings.
package accounts

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"
)

type Settings struct {
	Upload    int64 `json:"upload"`
	Download  int64 `json:"download"`
	Source    int64 `json:"source"`
	Processed int64 `json:"processed"`
}
type Account struct {
	ID     int64  `json:"id"`
	UserID int64  `json:"userId"`
	Name   string `json:"name"`
	Bot    bool   `json:"bot"`
}
type DB struct {
	*sql.DB
	dir string
	box cipher.AEAD
}

func Open(dir string) (*DB, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "worker.sqlite")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = file.Close(); err != nil {
		return nil, err
	}
	conn, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	conn.SetMaxOpenConns(1)
	db := &DB{DB: conn, dir: dir}
	if err = db.init(); err != nil {
		conn.Close()
		return nil, err
	}
	return db, nil
}

func (db *DB) init() error {
	_, err := db.Exec(`PRAGMA busy_timeout=5000;
 CREATE TABLE IF NOT EXISTS accounts(
 id INTEGER PRIMARY KEY AUTOINCREMENT, user_id INTEGER UNIQUE, name TEXT NOT NULL, session BLOB NOT NULL,
 is_bot INTEGER NOT NULL DEFAULT 0);
 CREATE TABLE IF NOT EXISTS settings(
 singleton INTEGER PRIMARY KEY CHECK(singleton=1), upload INTEGER NOT NULL, download INTEGER NOT NULL,
 source INTEGER NOT NULL, processed INTEGER NOT NULL);
 CREATE TABLE IF NOT EXISTS metadata(key TEXT PRIMARY KEY, value BLOB NOT NULL);
 CREATE TABLE IF NOT EXISTS worker_config(singleton INTEGER PRIMARY KEY CHECK(singleton=1),
 version INTEGER NOT NULL, part_bytes INTEGER NOT NULL, threads INTEGER NOT NULL,
 parallel_parts INTEGER NOT NULL, max_threads INTEGER NOT NULL, credentials BLOB NOT NULL,
 upload_dc INTEGER NOT NULL DEFAULT 0, upload_media_only INTEGER NOT NULL DEFAULT 0,
 url_scraping TEXT NOT NULL DEFAULT '');
 CREATE TABLE IF NOT EXISTS storage(singleton INTEGER PRIMARY KEY CHECK(singleton=1),
 channel_id INTEGER NOT NULL, main_account INTEGER NOT NULL, revision INTEGER NOT NULL);
 CREATE TABLE IF NOT EXISTS account_roles(account_id INTEGER PRIMARY KEY, upload INTEGER NOT NULL,
 download INTEGER NOT NULL, stream INTEGER NOT NULL, can_delete INTEGER NOT NULL);`)
	if err != nil {
		return err
	}
	// Upgrade existing installations without rewriting credentials or sessions.
	var botColumn bool
	if err = db.QueryRow("SELECT EXISTS(SELECT 1 FROM pragma_table_info('accounts') WHERE name='is_bot')").Scan(&botColumn); err != nil {
		return err
	}
	if !botColumn {
		if _, err = db.Exec("ALTER TABLE accounts ADD COLUMN is_bot INTEGER NOT NULL DEFAULT 0"); err != nil {
			return err
		}
	}
	for column, initial := range map[string]string{"upload_dc": "0", "upload_media_only": "0", "upload_threads": "3", "upload_connections": "3", "upload_parallel_parts": "1", "upload_max_threads": "24"} {
		var present bool
		if err = db.QueryRow("SELECT EXISTS(SELECT 1 FROM pragma_table_info('worker_config') WHERE name=?)", column).Scan(&present); err != nil {
			return err
		}
		if !present {
			if _, err = db.Exec("ALTER TABLE worker_config ADD COLUMN " + column + " INTEGER NOT NULL DEFAULT " + initial); err != nil {
				return err
			}
		}
	}
	var scraperColumn bool
	if err = db.QueryRow("SELECT EXISTS(SELECT 1 FROM pragma_table_info('worker_config') WHERE name='url_scraping')").Scan(&scraperColumn); err != nil {
		return err
	}
	if !scraperColumn {
		if _, err = db.Exec("ALTER TABLE worker_config ADD COLUMN url_scraping TEXT NOT NULL DEFAULT ''"); err != nil {
			return err
		}
	}
	var check []byte
	err = db.QueryRow("SELECT value FROM metadata WHERE key='keycheck'").Scan(&check)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	path := filepath.Join(db.dir, "worker.key")
	key, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) && len(check) == 0 {
		key = make([]byte, 32)
		rand.Read(key)
		f, e := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			return e
		}
		_, err = f.Write(key)
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
	}
	if err != nil || len(key) != 32 {
		return errors.New("cannot read worker.key, restore the matching key from backup")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return err
	}
	db.box, err = cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return err
	}
	if len(check) == 0 {
		_, err = db.Exec("INSERT INTO metadata VALUES('keycheck',?)", db.box.Seal(nil, nil, nil, []byte("worker.key")))
		return err
	}
	if _, err = db.box.Open(nil, nil, check, []byte("worker.key")); err != nil {
		return errors.New("worker.key does not match worker.sqlite")
	}
	return nil
}

type Storage struct {
	db *DB
	id int64
}

func (db *DB) Session(id int64) Storage   { return Storage{db, id} }
func (s Storage) aad() []byte             { return []byte(fmt.Sprintf("telegram-session:%d", s.id)) }
func (s Storage) seal(data []byte) []byte { return s.db.box.Seal(nil, nil, data, s.aad()) }
func (s Storage) LoadSession(ctx context.Context) ([]byte, error) {
	var blob []byte
	if err := s.db.QueryRowContext(ctx, "SELECT session FROM accounts WHERE id=?", s.id).Scan(&blob); err != nil {
		return nil, err
	}
	return s.db.box.Open(nil, nil, blob, s.aad())
}
func (s Storage) StoreSession(ctx context.Context, data []byte) error {
	if len(data) == 0 {
		return errors.New("empty telegram session")
	}
	result, err := s.db.ExecContext(ctx, "UPDATE accounts SET session=? WHERE id=?", s.seal(data), s.id)
	if err != nil {
		return err
	}
	return requireOne(result)
}

func requireOne(r sql.Result) error {
	n, err := r.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New("unknown or mismatched account")
	}
	return nil
}
func (db *DB) add(tx *sql.Tx, account Account, data []byte) (int64, error) {
	if len(data) == 0 {
		return 0, errors.New("empty session")
	}
	res, err := tx.Exec("INSERT INTO accounts(user_id,name,is_bot,session) VALUES(NULLIF(?,0),?,?,X'')", account.UserID, account.Name, account.Bot)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	_, err = tx.Exec("UPDATE accounts SET session=? WHERE id=?", db.Session(id).seal(data), id)
	return id, err
}
func (db *DB) Add(uid int64, name string, data []byte) (int64, error) {
	return db.AddAccount(Account{UserID: uid, Name: name}, data)
}
func (db *DB) AddAccount(account Account, data []byte) (int64, error) {
	if account.UserID <= 0 {
		return 0, errors.New("invalid account")
	}
	tx, err := db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	id, err := db.add(tx, account, data)
	if err != nil {
		return 0, err
	}
	return id, tx.Commit()
}
func (db *DB) Identify(id, uid int64, name string) error {
	r, err := db.Exec("UPDATE accounts SET user_id=?,name=? WHERE id=? AND (user_id IS NULL OR user_id=?)", uid, name, id, uid)
	if err != nil {
		return err
	}
	return requireOne(r)
}
func (db *DB) Forget(id int64) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	r, err := tx.Exec("DELETE FROM accounts WHERE id=? AND NOT EXISTS(SELECT 1 FROM storage WHERE main_account=?)", id, id)
	if err != nil {
		return err
	}
	if err = requireOne(r); err != nil {
		return err
	}
	if _, err = tx.Exec("DELETE FROM account_roles WHERE account_id=?", id); err != nil {
		return err
	}
	return tx.Commit()
}
func (db *DB) List() ([]Account, error) {
	rows, err := db.Query("SELECT id,COALESCE(user_id,0),name,is_bot FROM accounts ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var users []Account
	for rows.Next() {
		var a Account
		if err = rows.Scan(&a.ID, &a.UserID, &a.Name, &a.Bot); err != nil {
			return nil, err
		}
		users = append(users, a)
	}
	return users, rows.Err()
}
func (db *DB) Settings() (Settings, error) {
	var s Settings
	err := db.QueryRow("SELECT upload,download,source,processed FROM settings WHERE singleton=1").Scan(&s.Upload, &s.Download, &s.Source, &s.Processed)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return s, err
}
func (db *DB) Save(s Settings) error {
	if s.Source <= 0 || s.Processed <= 0 {
		return errors.New("invalid channels")
	}
	r, err := db.Exec(`INSERT OR REPLACE INTO settings SELECT 1,?,?,?,?
 WHERE EXISTS(SELECT id FROM accounts WHERE id=?) AND EXISTS(SELECT id FROM accounts WHERE id=?)`,
		s.Upload, s.Download, s.Source, s.Processed, s.Upload, s.Download)
	if err != nil {
		return err
	}
	return requireOne(r)
}
func (db *DB) Imported() (bool, error) {
	var ok bool
	err := db.QueryRow("SELECT EXISTS(SELECT 1 FROM metadata WHERE key='imported')").Scan(&ok)
	return ok, err
}

// Import runs once. The old session is left untouched for rollback.
func (db *DB) Import(source, processed int64) error {
	if done, err := db.Imported(); err != nil || done {
		return err
	}
	data, err := os.ReadFile(filepath.Join(db.dir, "session.json"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if data != nil {
		id, err := db.add(tx, Account{Name: "บัญชีเดิม"}, data)
		if err != nil {
			return err
		}
		if source > 0 {
			if processed == 0 {
				processed = source
			}
			if _, err = tx.Exec("INSERT INTO settings VALUES(1,?,?,?,?)", id, id, source, processed); err != nil {
				return err
			}
		}
	}
	if _, err = tx.Exec("INSERT INTO metadata VALUES('imported',1)"); err != nil {
		return err
	}
	return tx.Commit()
}
