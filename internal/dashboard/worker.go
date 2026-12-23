package dashboard

import (
	"context"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"worker-telegram-backup/internal/accounts"
	"worker-telegram-backup/internal/backup"
	"worker-telegram-backup/internal/config"
	"worker-telegram-backup/internal/tgstore"
)

type workerControl struct {
	mu  sync.RWMutex
	ctx context.Context
	db  *accounts.DB
	cfg config.Config
}

func NewWorker(ctx context.Context, c config.Config, db *accounts.DB) (*Server, error) {
	dir := c.DataDir
	if c.Mode == "local" {
		dir = filepath.Join(dir, "local")
	}
	d := &Server{staging: filepath.Join(dir, "tmp"), control: &workerControl{ctx: ctx, db: db, cfg: c}}
	if err := os.MkdirAll(d.staging, 0700); err != nil {
		return nil, err
	}
	if c.Ready() {
		if err := d.applyConfig(c, false); err != nil {
			return nil, err
		}
	}
	d.mount(c.Mode)
	return d, nil
}

// Prepare the new index before committing settings. No worker session is
// started until its previous client has stopped. Pending download tickets stay valid.
func (d *Server) applyConfig(c config.Config, persist bool) error {
	ctl := d.control
	target := backup.UploadTarget{}
	if c.Mode == "telegram" {
		target = backup.UploadTarget{DC: c.UploadDC, MediaOnly: c.UploadMediaOnly}
	}
	// Changing only the upload route or scraper does not require reconnecting accounts.
	previous := ctl.cfg
	previous.URLScraping = c.URLScraping
	previous.UploadDC, previous.UploadMediaOnly = c.UploadDC, c.UploadMediaOnly
	if persist && d.service != nil && previous == c {
		if err := ctl.db.SaveWorker(c); err != nil {
			return err
		}
		c.Version++
		ctl.cfg, d.uploadTarget, d.scraperURL = c, target, c.URLScraping
		return nil
	}
	var manager *tgstore.Manager
	var service *backup.Service
	var err error
	if c.Mode == "local" {
		dir := filepath.Join(c.DataDir, "local")
		service, err = backup.Open(filepath.Join(dir, "index"), backup.Local{Root: filepath.Join(dir, "objects")}, c.PartSize)
	} else {
		manager = tgstore.NewManager(ctl.ctx, c, ctl.db)
		service, err = manager.Open(false)
	}
	if err == nil && persist {
		err = ctl.db.SaveWorker(c)
		c.Version++
	}
	if err != nil {
		if manager != nil {
			manager.Close()
		}
		return err
	}
	if d.accounts != nil {
		d.accounts.Close()
	}
	d.accounts = manager
	d.service = service
	d.uploadTarget, d.scraperURL = target, c.URLScraping
	d.partSize = c.PartSize
	d.parallelParts = c.DownloadParallelParts
	ctl.cfg = c
	if manager != nil {
		manager.Activate()
	}
	return nil
}

// This response is intentionally separate from the config and request types.
// Clients never receive stored API credentials, the phone, or session bytes.
func publicConfig(c config.Config) map[string]any {
	c.UploadSettings = c.UploadSettings.Effective()
	return map[string]any{
		"urlScraping": c.URLScraping, "hasFFmpeg": ffmpegAvailable(), "hasFFprobe": ffprobeAvailable(),
		"mode": c.Mode, "version": c.Version, "ready": c.Ready(), "hasApp": c.APIID > 0 && c.APIHash != "", "hasPhone": c.Phone != "",
		"uploadThreads": c.UploadThreads, "uploadConnections": c.UploadConnections, "uploadParallelParts": c.UploadParallelParts, "uploadMaxThreads": c.UploadMaxThreads,
		"uploadDC": c.UploadDC, "uploadMediaOnly": c.UploadMediaOnly,
		"partSizeMB": c.PartSize / 1000000, "downloadThreads": c.DownloadThreads,
		"parallelParts": c.DownloadParallelParts, "maxThreads": c.DownloadMaxThreads,
	}
}
func (d *Server) readConfig(w http.ResponseWriter, r *http.Request) {
	d.control.mu.RLock()
	defer d.control.mu.RUnlock()
	respond(w, 200, publicConfig(d.control.cfg))
}
func (d *Server) writeConfig(w http.ResponseWriter, r *http.Request) {
	fail := func(code int, msg string) { respond(w, code, map[string]string{"error": msg}) }
	if typ, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); typ != "application/json" {
		fail(415, "ต้องส่งข้อมูลเป็น JSON")
		return
	}
	var p struct {
		Version                                                                 int64
		PartSizeMB                                                              int64
		UploadDC                                                                *int
		URLScraping                                                             *string
		UploadMediaOnly                                                         *bool
		UploadThreads, UploadConnections, UploadParallelParts, UploadMaxThreads *int
		DownloadThreads, ParallelParts, MaxThreads                              int
		APIID                                                                   int
		APIHash, Phone                                                          string
		ClearPhone                                                              bool
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	dec.DisallowUnknownFields()
	if dec.Decode(&p) != nil || dec.Decode(new(any)) != io.EOF {
		fail(400, "ตรวจสอบรูปแบบข้อมูลที่ส่ง")
		return
	}
	ctl := d.control
	if !ctl.mu.TryLock() {
		fail(409, "มีงานกำลังทำอยู่ กรุณาลองบันทึกอีกครั้งเมื่องานเสร็จ")
		return
	}
	defer ctl.mu.Unlock()
	if d.jobs.busy() {
		fail(409, "รอให้คิวอัปโหลดจาก URL เสร็จก่อนเปลี่ยนการตั้งค่า")
		return
	}
	if d.accounts != nil && d.accounts.SigningIn() {
		fail(409, "ปิดหน้าต่างเข้าสู่ระบบก่อนเปลี่ยนการตั้งค่า")
		return
	}
	c := ctl.cfg
	if p.Version != c.Version {
		fail(409, "การตั้งค่าถูกเปลี่ยนจากหน้าต่างอื่น กรุณาโหลดหน้าใหม่")
		return
	}
	if p.PartSizeMB < 1 || p.PartSizeMB > 1900 {
		fail(400, "ขนาดส่วนต้องอยู่ระหว่าง 1 ถึง 1,900 MB")
		return
	}
	c.PartSize = p.PartSizeMB * 1000000
	if p.UploadDC != nil || p.UploadMediaOnly != nil {
		if c.Mode != "telegram" {
			fail(400, "การเลือก DC ใช้ได้ในโหมด Telegram")
			return
		}
		if p.UploadDC != nil {
			c.UploadDC = *p.UploadDC
			c.UploadMediaOnly = false
		}
		if p.UploadMediaOnly != nil {
			c.UploadMediaOnly = *p.UploadMediaOnly
		}
	}
	if p.UploadThreads != nil || p.UploadConnections != nil || p.UploadParallelParts != nil || p.UploadMaxThreads != nil {
		c.UploadSettings = c.UploadSettings.Effective()
		if p.UploadThreads != nil {
			c.UploadThreads = *p.UploadThreads
		}
		if p.UploadConnections != nil {
			c.UploadConnections = *p.UploadConnections
		}
		if p.UploadParallelParts != nil {
			c.UploadParallelParts = *p.UploadParallelParts
		}
		if p.UploadMaxThreads != nil {
			c.UploadMaxThreads = *p.UploadMaxThreads
		}
		if err := c.UploadSettings.ValidateUpload(); err != nil {
			fail(400, err.Error())
			return
		}
	}
	c.DownloadThreads = p.DownloadThreads
	c.DownloadParallelParts = p.ParallelParts
	c.DownloadMaxThreads = p.MaxThreads
	if p.URLScraping != nil {
		endpoint, err := normalizedScraper(*p.URLScraping)
		if err != nil {
			fail(400, err.Error())
			return
		}
		c.URLScraping = endpoint
	}
	p.APIHash = strings.TrimSpace(p.APIHash)
	if p.APIID != 0 || p.APIHash != "" {
		if p.APIID == 0 || p.APIHash == "" {
			fail(400, "กรอก API ID และ API Hash ให้ครบทั้งคู่")
			return
		}
		c.APIID = p.APIID
		c.APIHash = p.APIHash
	}
	p.Phone = strings.TrimSpace(p.Phone)
	if p.ClearPhone && p.Phone != "" {
		fail(400, "เลือกใส่เบอร์ใหม่หรือลบเบอร์เดิมอย่างใดอย่างหนึ่ง")
		return
	}
	if p.ClearPhone || p.Phone != "" {
		c.Phone = p.Phone
	}
	if err := c.Validate(); err != nil {
		fail(400, err.Error())
		return
	}
	if err := d.applyConfig(c, true); err != nil {
		fail(500, "บันทึกไม่สำเร็จ ตรวจพื้นที่เก็บข้อมูลและฐานข้อมูล")
		return
	}
	respond(w, 200, publicConfig(ctl.cfg))
}
