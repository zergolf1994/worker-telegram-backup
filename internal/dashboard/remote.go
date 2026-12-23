package dashboard

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"strings"
	"time"

	"worker-telegram-backup/internal/backup"
	"worker-telegram-backup/internal/tgstore"
)

type remoteRequest struct {
	URL        string `json:"url"`
	Channel    string `json:"channel"`
	PartSizeMB *int64 `json:"partSizeMB"`
	UploadDC   *int   `json:"uploadDC,omitempty"`
}

type remoteEvent struct {
	Reencoded    bool         `json:"reencoded,omitempty"`
	Segments     int          `json:"segments,omitempty"`
	SegmentCount int          `json:"segmentCount,omitempty"`
	Stage        string       `json:"stage"`
	Name         string       `json:"name,omitempty"`
	Done         int64        `json:"done"`
	Total        int64        `json:"total"`
	File         *backup.File `json:"file,omitempty"`
	Error        string       `json:"error,omitempty"`
}

type remoteProgress struct {
	notify func(remoteEvent) error
	event  remoteEvent
	last   time.Time
}

func (p *remoteProgress) report() error {
	p.last = time.Now()
	if p.notify == nil {
		return nil
	}
	return p.notify(p.event)
}
func (p *remoteProgress) Write(data []byte) (int, error) {
	p.event.Done += int64(len(data))
	if p.event.Done == p.event.Total || time.Since(p.last) >= 350*time.Millisecond {
		if err := p.report(); err != nil {
			return 0, err
		}
	}
	return len(data), nil
}

// Remote URLs may contain signed query parameters. Never store, log or echo
// the request URL, upstream response bodies or raw net/http errors.
func (d *Server) remoteUpload(w http.ResponseWriter, r *http.Request) {
	fail := func(code int, reason string) {
		respond(w, code, map[string]string{"error": reason})
	}
	if typ, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); typ != "application/json" {
		fail(415, "ส่งลิงก์เป็น JSON")
		return
	}
	var input remoteRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	dec.DisallowUnknownFields()
	if dec.Decode(&input) != nil || dec.Decode(new(any)) != io.EOF || (input.Channel != "source" && input.Channel != "processed") {
		fail(400, "ตรวจสอบลิงก์และหมวดไฟล์")
		return
	}
	target := d.targetForUpload(input.UploadDC)
	if !d.service.ValidUploadDC(target) {
		fail(400, invalidUploadDC)
		return
	}
	partSize := d.partSize
	if mb := input.PartSizeMB; mb != nil {
		if *mb < 1 || *mb > 1900 {
			fail(400, "ขนาดต่อส่วนต้องเป็นจำนวนเต็ม 1–1,900 MB")
			return
		}
		partSize = *mb * 1000000
	}
	req, err := http.NewRequest(http.MethodGet, strings.TrimSpace(input.URL), nil)
	if err != nil || validateRemoteURL(req.URL) != nil {
		fail(400, "ใช้ลิงก์ HTTP หรือ HTTPS สาธารณะสำหรับไฟล์โดยตรงหรือหน้าวิดีโอ MissAV")
		return
	}
	if isMissAV(req.URL) {
		if d.scraperURL == "" {
			fail(400, "ตั้งค่า URL Scraping ในการตั้งค่า Worker ก่อนใช้ MissAV")
			return
		}
		if !ffmpegAvailable() {
			fail(503, missingFFmpeg)
			return
		}
		if !ffprobeAvailable() {
			fail(503, "ต้องติดตั้ง ffprobe ใน PATH ของเครื่อง Worker เพื่อตรวจวิดีโอ MissAV")
			return
		}
	}
	if d.accounts != nil && !d.accounts.Snapshot().CanWrite {
		fail(503, tgstore.ErrNoWorker.Error())
		return
	}

	if r.URL.Query().Get("background") == "1" {
		d.enqueueRemote(w, req, input.Channel, partSize, target)
		return
	}

	var progress remoteProgress
	started := false
	if r.URL.Query().Get("progress") == "1" {
		progress.notify = func(event remoteEvent) error {
			if !started {
				w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
				started = true
			}
			if err := json.NewEncoder(w).Encode(event); err != nil {
				return err
			}
			return http.NewResponseController(w).Flush()
		}
	}
	file, code, reason := d.transferRemote(req.WithContext(r.Context()), input.Channel, partSize, target, &progress)
	if r.Context().Err() != nil {
		return
	}
	if !started {
		if reason != "" {
			fail(code, reason)
			return
		}
		respond(w, code, file)
		return
	}
	if reason != "" {
		_ = progress.notify(remoteEvent{Stage: "error", Error: reason})
		return
	}
	progress.event.Stage = "done"
	progress.event.File = &file
	_ = progress.report()
}

// Both the streaming API and the queue use the same source checks and cleanup.
func (d *Server) transferRemote(req *http.Request, channel string, partSize int64, target backup.UploadTarget, progress *remoteProgress) (backup.File, int, string) {
	fail := func(code int, message string) (backup.File, int, string) {
		return backup.File{}, code, message
	}
	if isMissAV(req.URL) {
		return d.transferMissAV(req, channel, partSize, target, progress)
	}
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := d.remote.Do(req)
	if err != nil {
		if errors.Is(err, errBlockedAddress) {
			return fail(400, "ปลายทางของลิงก์ไม่ได้รับอนุญาต")
		}
		return fail(502, "เชื่อมต่อต้นทางไม่ได้ ตรวจลิงก์หรือวันหมดอายุแล้วลองใหม่")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Range") != "" {
		return fail(502, fmt.Sprintf("ต้นทางตอบ HTTP %d ต้องใช้ลิงก์ที่ส่งไฟล์เต็ม", resp.StatusCode))
	}
	if enc := resp.Header.Get("Content-Encoding"); enc != "" && !strings.EqualFold(enc, "identity") {
		return fail(422, "ต้นทางบีบอัดข้อมูลระหว่างส่ง กรุณาใช้ลิงก์ดาวน์โหลดไฟล์โดยตรง")
	}
	size := resp.ContentLength
	limit := partSize * backup.MaxParts
	if size == 0 {
		return fail(422, "ต้นทางส่งไฟล์ว่าง")
	}
	if size > limit {
		return fail(413, "ไฟล์มีมากกว่า 10,000 ส่วน กรุณาเพิ่มขนาดต่อส่วน")
	}
	typ, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	reader := bufio.NewReaderSize(resp.Body, 32<<10)
	head, _ := reader.Peek(512)
	if typ == "text/html" || typ == "application/xhtml+xml" || strings.HasPrefix(http.DetectContentType(head), "text/html") {
		return fail(422, "ลิงก์นี้เปิดหน้าเว็บ กรุณาใช้ลิงก์ดาวน์โหลดไฟล์โดยตรง")
	}
	_, params, _ := mime.ParseMediaType(resp.Header.Get("Content-Disposition"))
	name := remoteFilename(params["filename"], req.URL.Path, resp.Request.URL.Path)
	var src io.Reader = reader
	if size < 0 {
		// Telegram needs the size before the first part. Spool only size-less
		// responses and cap their temporary disk consumption.
		const unknownLimit int64 = 8 << 30
		limit = min(limit, unknownLimit)
		progress.event = remoteEvent{Stage: "fetching", Name: name}
		if progress.report() != nil {
			return fail(502, "การโอนถูกยกเลิก")
		}
		tmp, err := os.CreateTemp(d.staging, "remote-*")
		if err != nil {
			return fail(507, "สร้างไฟล์ชั่วคราวไม่ได้ ตรวจพื้นที่ว่างของ Worker")
		}
		defer func() { tmp.Close(); os.Remove(tmp.Name()) }()
		size, err = io.Copy(io.MultiWriter(tmp, progress), io.LimitReader(reader, limit+1))
		if err != nil {
			return fail(502, "รับไฟล์ไม่ครบ ตรวจต้นทางและพื้นที่ว่างของ Worker")
		}
		if size == 0 {
			return fail(422, "ต้นทางส่งไฟล์ว่าง")
		}
		if size > limit {
			if limit == unknownLimit {
				return fail(413, "ต้นทางไม่แจ้งขนาดและไฟล์เกิน 8 GiB กรุณาใช้ลิงก์ที่ระบุขนาดไฟล์")
			}
			return fail(413, "ไฟล์มีมากกว่า 10,000 ส่วน กรุณาเพิ่มขนาดต่อส่วน")
		}
		if _, err = tmp.Seek(0, io.SeekStart); err != nil {
			return fail(500, "อ่านไฟล์ชั่วคราวไม่ได้")
		}
		src = tmp
	}
	return d.uploadRemoteSource(req, channel, partSize, target, progress, name, size, src)
}

func (d *Server) uploadRemoteSource(req *http.Request, channel string, partSize int64, target backup.UploadTarget, progress *remoteProgress, name string, size int64, src io.Reader) (backup.File, int, string) {
	fail := func(code int, message string) (backup.File, int, string) {
		return backup.File{}, code, message
	}
	if req.Context().Err() != nil {
		return fail(502, "การโอนถูกยกเลิก")
	}
	progress.event = remoteEvent{Stage: "uploading", Name: name, Total: size, Reencoded: progress.event.Reencoded}
	if progress.report() != nil {
		return fail(502, "การโอนถูกยกเลิก")
	}
	file, err := d.service.UploadToDC(req.Context(), channel, name, size, partSize, target, io.TeeReader(src, progress))
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return fail(502, "การโอนถูกยกเลิก")
		}
		if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
			return fail(502, "ต้นทางส่งข้อมูลไม่ครบตามขนาดไฟล์")
		}
		code, message := failureDetails(err)
		return fail(code, message)
	}
	return file, http.StatusCreated, ""
}
