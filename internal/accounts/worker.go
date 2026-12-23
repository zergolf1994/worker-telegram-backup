package accounts

import (
	"database/sql"
	"encoding/json"
	"errors"
	"worker-telegram-backup/internal/config"
)

type credentials struct {
	APIID          int
	APIHash, Phone string
}

const configAAD = "telegram-worker-credentials-v1"

func (db *DB) WorkerConfig(base config.Config) (config.Config, error) {
	c := base
	var sealed []byte
	err := db.QueryRow(`SELECT version,part_bytes,threads,parallel_parts,max_threads,credentials,upload_dc,upload_media_only,upload_threads,upload_connections,upload_parallel_parts,upload_max_threads,url_scraping
 FROM worker_config WHERE singleton=1`).Scan(&c.Version, &c.PartSize, &c.DownloadThreads, &c.DownloadParallelParts, &c.DownloadMaxThreads, &sealed, &c.UploadDC, &c.UploadMediaOnly, &c.UploadThreads, &c.UploadConnections, &c.UploadParallelParts, &c.UploadMaxThreads, &c.URLScraping)
	if errors.Is(err, sql.ErrNoRows) {
		c, err = config.Legacy(base)
		if err != nil {
			return base, err
		}
		if !c.Ready() {
			return c, nil
		}
		if err = db.SaveWorker(c); err != nil {
			return base, err
		}
		c.Version++
		return c, nil
	}
	if err != nil {
		return base, err
	}
	data, err := db.box.Open(nil, nil, sealed, []byte(configAAD))
	if err != nil {
		return base, errors.New("cannot decrypt Telegram credentials with worker.key")
	}
	var secret credentials
	if err = json.Unmarshal(data, &secret); err != nil {
		return base, errors.New("invalid saved Telegram credentials")
	}
	c.APIID, c.APIHash, c.Phone = secret.APIID, secret.APIHash, secret.Phone
	if c.Mode == "telegram" && c.APIID == 0 && c.APIHash == "" {
		return c, nil
	}
	return c, c.Validate()
}

func (db *DB) SaveWorker(c config.Config) error {
	if err := c.Validate(); err != nil {
		return err
	}
	data, err := json.Marshal(credentials{c.APIID, c.APIHash, c.Phone})
	if err != nil {
		return err
	}
	sealed := db.box.Seal(nil, nil, data, []byte(configAAD))
	res, err := db.Exec(`INSERT INTO worker_config(singleton,version,part_bytes,threads,parallel_parts,max_threads,credentials,upload_dc,upload_media_only,upload_threads,upload_connections,upload_parallel_parts,upload_max_threads,url_scraping)
 VALUES(1,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(singleton) DO UPDATE SET version=excluded.version,part_bytes=excluded.part_bytes,
 threads=excluded.threads,parallel_parts=excluded.parallel_parts,max_threads=excluded.max_threads,credentials=excluded.credentials,
 upload_dc=excluded.upload_dc, upload_media_only=excluded.upload_media_only,
 upload_threads=excluded.upload_threads,upload_connections=excluded.upload_connections,
 upload_parallel_parts=excluded.upload_parallel_parts,upload_max_threads=excluded.upload_max_threads,url_scraping=excluded.url_scraping
 WHERE worker_config.version=?`, c.Version+1, c.PartSize, c.DownloadThreads, c.DownloadParallelParts, c.DownloadMaxThreads, sealed, c.UploadDC, c.UploadMediaOnly, c.UploadThreads, c.UploadConnections, c.UploadParallelParts, c.UploadMaxThreads, c.URLScraping, c.Version)
	if err != nil {
		return err
	}
	return requireOne(res)
}
