// Package dashboard serves the worker API and embedded web UI.
package dashboard

import (
	"crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"mime"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"worker-telegram-backup/internal/backup"
	"worker-telegram-backup/internal/tgstore"
)

//go:embed index.html app.css app.js remote.js accounts.js benchmark.js worker.js upload-speed.js worker.css icon.svg
var assets embed.FS

type ticket struct {
	path, name string
	size       int64
	timer      *time.Timer
}

type Server struct {
	http.Handler
	remote        *http.Client
	scraperURL    string
	jobs          remoteQueue
	uploads       uploadResults
	uploadGate    sync.RWMutex
	uploadTarget  backup.UploadTarget
	control       *workerControl
	partSize      int64
	accounts      *tgstore.Manager
	routes        sync.RWMutex
	service       *backup.Service
	staging       string
	parallelParts int
	mu            sync.Mutex
	pending       map[string]ticket
}

func New(s *backup.Service, mode string, partSize int64, staging string, parallelParts int, managers ...*tgstore.Manager) *Server {
	d := &Server{service: s, staging: staging, partSize: partSize, parallelParts: parallelParts}
	if len(managers) > 0 {
		d.accounts = managers[0]
	}
	d.mount(mode)
	return d
}

func (d *Server) mount(mode string) {
	// The listener is fixed at startup, independent of live account changes.
	public := d.control != nil && d.control.cfg.PublicDashboard()
	d.remote = newRemoteClient()
	d.pending = make(map[string]ticket)
	mux := http.NewServeMux()
	if d.control != nil {
		mux.HandleFunc("GET /api/config", d.readConfig)
		mux.HandleFunc("POST /api/config", d.writeConfig)
	}
	if d.accounts != nil || d.control != nil && mode == "telegram" {
		d.accountRoutes(mux)
	}
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		respond(w, 200, map[string]any{"status": "ok", "mode": mode, "public": public})
	})
	mux.HandleFunc("GET /api/files", func(w http.ResponseWriter, r *http.Request) {
		s := d.service
		respond(w, 200, map[string]any{
			"route": d.routeKey(),
			"mode":  mode, "currentDC": s.CurrentDC(), "sharedChannel": s.SharedChannel(),
			"uploadDC": d.uploadTarget.DC, "uploadMediaOnly": d.uploadTarget.MediaOnly,
			"partSize": d.partSize, "files": s.List(), "benchmarkProfiles": backup.BenchmarkProfiles(),
			"downloadLimit": s.DownloadLimit(),
		})
	})
	mux.HandleFunc("POST /api/dc", d.dcInfo)
	mux.HandleFunc("POST /api/files/{id}/dc", d.fileDC)
	mux.HandleFunc("POST /api/files", d.upload)
	mux.HandleFunc("POST /api/files/upload-benchmark", d.uploadBenchmark)
	mux.HandleFunc("GET /api/files/upload-result", d.uploadResult)
	mux.HandleFunc("POST /api/files/remote", d.remoteUpload)
	mux.HandleFunc("GET /api/files/remote/jobs", d.listRemoteJobs)
	mux.HandleFunc("DELETE /api/files/remote/jobs/{job}", d.cancelRemoteJob)
	mux.HandleFunc("DELETE /api/files/remote/jobs", d.clearRemoteHistory)
	mux.HandleFunc("GET /api/files/{id}/stream", d.stream)
	mux.HandleFunc("POST /api/files/{id}/prepare", d.prepare)
	mux.HandleFunc("POST /api/files/{id}/benchmark", d.benchmark)
	mux.HandleFunc("GET /api/downloads/{token}", d.download)
	mux.HandleFunc("DELETE /api/files/{id}", d.delete)
	mux.Handle("GET /", http.FileServerFS(assets))
	protected := http.NewCrossOriginProtection().Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if d.control != nil && r.URL.Path != "/api/config" && strings.HasPrefix(r.URL.Path, "/api/") {
			d.control.mu.RLock()
			defer d.control.mu.RUnlock()
			if !d.control.cfg.Ready() {
				respond(w, 428, map[string]string{"error": "กรุณาตั้งค่า Worker ก่อนเข้าสู่ระบบ"})
				return
			}
		}
		if (strings.HasPrefix(r.URL.Path, "/api/files") || r.URL.Path == "/api/dc") && d.accounts != nil {
			d.routes.RLock()
			defer d.routes.RUnlock()
			if key := r.Header.Get("X-Backup-Route"); key != "" && key != d.routeKey() {
				respond(w, 409, map[string]string{"error": "บัญชีหรือแชนแนลเปลี่ยนไป กรุณารีเฟรชก่อนส่งคำขออีกครั้ง"})
				return
			}
		}
		if r.Method == http.MethodPost && (r.URL.Path == "/api/files" || r.URL.Path == "/api/files/remote") {
			if !d.uploadGate.TryRLock() {
				respond(w, 409, map[string]string{"error": "รอให้ทดสอบอัปโหลดเสร็จก่อน"})
				return
			}
			defer d.uploadGate.RUnlock()
		}
		mux.ServeHTTP(w, r)
	}))
	d.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		if !public && host != "127.0.0.1" && host != "localhost" {
			http.Error(w, "Local requests only", http.StatusForbidden)
			return
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
		protected.ServeHTTP(w, r)
	})
}

func respond(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func failure(w http.ResponseWriter, err error) {
	code, message := failureDetails(err)
	respond(w, code, map[string]string{"error": message})
}

func partNumbers(parts []int) string {
	labels := make([]string, 0, min(len(parts), 12))
	for _, n := range parts[:min(len(parts), 12)] {
		labels = append(labels, fmt.Sprintf(".%03d", n))
	}
	if len(parts) > len(labels) {
		labels = append(labels, fmt.Sprintf("อีก %d ส่วน", len(parts)-len(labels)))
	}
	return strings.Join(labels, ", ")
}

func failureDetails(err error) (int, string) {
	var check *backup.PartCheckError
	var uploadErr *tgstore.UploadDCError
	code, message := 502, "ดำเนินการไม่สำเร็จ ตรวจสอบพื้นที่เก็บข้อมูลและบันทึกของ worker แล้วลองใหม่"
	switch {
	case errors.As(err, &uploadErr):
		code, message = 502, uploadErr.Error()
		log.Printf("telegram upload failed: %s", message)
	case errors.Is(err, tgstore.ErrStale):
		code, message = 409, tgstore.ErrStale.Error()
	case errors.Is(err, tgstore.ErrNoWorker):
		code, message = 503, tgstore.ErrNoWorker.Error()
	case errors.Is(err, tgstore.ErrOffline), errors.Is(err, tgstore.ErrWait):
		code, message = 503, err.Error()
	case errors.Is(err, tgstore.ErrBotToken):
		code, message = 400, tgstore.ErrBotToken.Error()
	case errors.Is(err, tgstore.ErrDuplicate):
		code, message = 409, tgstore.ErrDuplicate.Error()
	case errors.Is(err, tgstore.ErrUserHistory):
		code, message = 503, tgstore.ErrUserHistory.Error()
	case errors.Is(err, tgstore.ErrChallenge), errors.Is(err, tgstore.ErrAccess), errors.Is(err, tgstore.ErrSelected):
		code, message = 400, err.Error()
	case errors.Is(err, tgstore.ErrLoginBusy):
		code, message = 409, err.Error()
	case errors.As(err, &check):
		code, message = 404, "ยังไม่ได้เริ่มดาวน์โหลด"
		if len(check.Missing) > 0 {
			message += " · ไม่พบไฟล์ที่ตรงกับรายการ " + partNumbers(check.Missing)
		}
		if len(check.WrongSize) > 0 {
			code = 422
			message += " · ขนาดไฟล์ไม่ตรง " + partNumbers(check.WrongSize)
		}
	case errors.Is(err, backup.ErrInvalid):
		code, message = 400, "ตรวจสอบชื่อไฟล์ ขนาดไฟล์ หมวด และหมายเลขส่วนอีกครั้ง"
	case errors.Is(err, backup.ErrIntegrity):
		code, message = 422, "ข้อมูลไม่ครบหรือ SHA-256 ไม่ตรง จึงระงับการดาวน์โหลด"
	case errors.Is(err, backup.ErrBenchmarkBusy):
		code, message = 409, "มีการทดสอบความเร็วอยู่แล้ว รอให้จบก่อนเริ่มรอบใหม่"
	case errors.Is(err, backup.ErrBusy):
		code, message = 409, "กำลังใช้งานไฟล์นี้ ลองอีกครั้งเมื่อเสร็จ"
	case errors.Is(err, fs.ErrNotExist):
		code, message = 404, "ไม่พบไฟล์หรือบางส่วนของไฟล์ ลองรีเฟรชรายการ"
	default:
		log.Printf("backup operation failed: %v", err)
	}
	return code, message
}

const invalidUploadDC = "เลือก Auto หรือ DC1–DC5 สำหรับการอัปโหลดผ่าน Telegram"

// Legacy clients can supply a DC. New dashboard uploads inherit the stored setting.
func (d *Server) targetForUpload(override *int) backup.UploadTarget {
	if override != nil && *override != d.uploadTarget.DC {
		return backup.UploadTarget{DC: *override}
	}
	return d.uploadTarget
}

func (d *Server) upload(w http.ResponseWriter, r *http.Request) {
	key := uploadKey{route: d.routeKey(), id: r.Header.Get("X-Upload-ID")}
	if key.id != "" {
		if !validUploadID(key.id) {
			respond(w, 400, map[string]string{"error": "รหัสงานอัปโหลดไม่ถูกต้อง"})
			return
		}
		if previous, exists := d.uploads.start(key, time.Now()); exists {
			respond(w, previous.code, previous)
			return
		}
	}
	f, code, message := d.receiveUpload(r)
	if key.id != "" {
		state := "done"
		if message != "" {
			state = "error"
		}
		d.uploads.finish(key, uploadResult{State: state, Error: message, code: code}, time.Now())
	}
	if message != "" {
		respond(w, code, map[string]string{"error": message})
		return
	}
	respond(w, code, f)
}

func (d *Server) receiveUpload(r *http.Request) (backup.File, int, string) {
	if strings.TrimSpace(r.Header.Get("Content-Type")) != "application/octet-stream" {
		return backup.File{}, 415, "ส่งไฟล์เป็น application/octet-stream"
	}
	q := r.URL.Query()
	var dc *int
	if values, ok := q["uploadDC"]; ok {
		n, err := strconv.Atoi(q.Get("uploadDC"))
		if len(values) != 1 || err != nil {
			return backup.File{}, 400, invalidUploadDC
		}
		dc = &n
	}
	target := d.targetForUpload(dc)
	if !d.service.ValidUploadDC(target) {
		return backup.File{}, 400, invalidUploadDC
	}
	partSize := d.partSize
	if v := q.Get("partSizeMB"); v != "" {
		mb, parseErr := strconv.ParseInt(v, 10, 64)
		if parseErr != nil || mb < 1 || mb > 1900 {
			return backup.File{}, 400, "ขนาดต่อส่วนต้องเป็นจำนวนเต็ม 1–1,900 MB"
		}
		partSize = mb * 1000000
	}
	f, err := d.service.UploadToDC(r.Context(), q.Get("channel"), q.Get("name"), r.ContentLength, partSize, target, r.Body)
	if err != nil {
		code, message := failureDetails(err)
		return backup.File{}, code, message
	}
	return f, 201, ""
}

func (d *Server) delete(w http.ResponseWriter, r *http.Request) {
	if err := d.service.Delete(r.Context(), r.PathValue("id")); err != nil {
		failure(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Stage a verified file before handing the browser a short-lived, single-use URL.
// This keeps large downloads out of the browser's JS heap and errors in the UI.
func (d *Server) prepare(w http.ResponseWriter, r *http.Request) {
	f, ok := d.service.Find(r.PathValue("id"))
	if !ok {
		failure(w, fs.ErrNotExist)
		return
	}
	n := 0
	if v := r.URL.Query().Get("part"); v != "" {
		var err error
		n, err = strconv.Atoi(v)
		if err != nil || n < 0 || n > len(f.Parts) {
			failure(w, backup.ErrInvalid)
			return
		}
	}
	tmp, err := os.CreateTemp(d.staging, "restore-*")
	if err != nil {
		failure(w, err)
		return
	}
	size := f.Size
	if n != 0 {
		size = f.Parts[n-1].Size
	}
	// The dashboard opts into a stream. Other callers still receive a single
	// JSON response with the original HTTP status after verification.
	live := r.URL.Query().Get("progress") == "1"
	var notify backup.PartProgress
	if live {
		w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
		progress := &restoreProgress{response: w, total: size, parts: f.Parts, active: make(map[int]*partMeter)}
		err = progress.report(nil)
		notify = progress.update
	}
	if err == nil {
		err = d.service.RestoreFile(r.Context(), f.ID, n, tmp, d.parallelParts, notify)
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = r.Context().Err()
	}
	if err != nil {
		os.Remove(tmp.Name())
		if r.Context().Err() != nil {
			return
		}
		if live {
			// Headers were already flushed. Never issue a ticket on failure.
			_, message := failureDetails(err)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": message})
		} else {
			failure(w, err)
		}
		return
	}
	var b [24]byte
	rand.Read(b[:])
	token := hex.EncodeToString(b[:])
	t := ticket{path: tmp.Name(), name: f.PartName(n), size: size}
	d.mu.Lock()
	t.timer = time.AfterFunc(10*time.Minute, func() {
		if v, ok := d.take(token); ok {
			os.Remove(v.path)
		}
	})
	d.pending[token] = t
	d.mu.Unlock()
	result := map[string]string{"url": "/api/downloads/" + token}
	if live {
		if err := json.NewEncoder(w).Encode(result); err != nil || http.NewResponseController(w).Flush() != nil {
			if v, ok := d.take(token); ok {
				os.Remove(v.path)
			}
		}
		return
	}
	respond(w, 200, result)
}

func (d *Server) take(token string) (ticket, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	t, ok := d.pending[token]
	if ok {
		t.timer.Stop()
		delete(d.pending, token)
	}
	return t, ok
}

func (d *Server) download(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	t, ok := d.take(r.PathValue("token"))
	if !ok {
		failure(w, fs.ErrNotExist)
		return
	}
	defer os.Remove(t.path)
	src, err := os.Open(t.path)
	if err != nil {
		failure(w, err)
		return
	}
	defer src.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": t.name}))
	w.Header().Set("Content-Length", strconv.FormatInt(t.size, 10))
	if _, err = io.Copy(w, src); err != nil {
		log.Printf("download interrupted: %v", err)
	}
}

func (d *Server) Close() {
	d.jobs.close()
	if d.control != nil && d.accounts != nil {
		d.accounts.Close()
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for token, t := range d.pending {
		t.timer.Stop()
		os.Remove(t.path)
		delete(d.pending, token)
	}
}
