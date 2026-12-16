package dashboard

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strconv"
	"time"

	"worker-telegram-backup/internal/backup"
)

type speedEvent struct {
	Stage          string  `json:"stage"`
	Threads        int     `json:"threads"`
	Done           int64   `json:"done"`
	Seconds        float64 `json:"seconds"`
	BytesPerSecond float64 `json:"bytesPerSecond"`
}
type speedSend func(context.Context, int, int64, io.Reader, func(int64) error) error

func compareUploads(ctx context.Context, sample io.ReaderAt, size int64, send speedSend, notify func(speedEvent) error) error {
	for _, n := range []int{3, 8, 16, 24} {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := notify(speedEvent{Stage: "start", Threads: n}); err != nil {
			return err
		}
		start := time.Now()
		last := start
		report := func(stage string, done int64) error {
			now := time.Now()
			if stage == "progress" && now.Sub(last) < 250*time.Millisecond {
				return nil
			}
			last = now
			elapsed := max(now.Sub(start).Seconds(), 1e-9)
			return notify(speedEvent{Stage: stage, Threads: n, Done: done, Seconds: elapsed, BytesPerSecond: float64(done) / elapsed})
		}
		if err := send(ctx, n, size, io.NewSectionReader(sample, 0, size), func(done int64) error { return report("progress", done) }); err != nil {
			return err
		}
		if err := report("done", size); err != nil {
			return err
		}
	}
	return nil
}

func discardSample(f *os.File) { f.Close(); os.Remove(f.Name()) }

type sampleReader struct {
	ctx context.Context
	src io.Reader
}

func (r sampleReader) Read(b []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.src.Read(b)
}

// Stage once, before timing any round. Browser file names/paths are not sent.
func speedSample(r *http.Request, dir string) (*os.File, int64, error) {
	var src io.Reader = r.Body
	size := r.ContentLength
	if r.URL.Query().Has("sampleMB") {
		mb, err := strconv.ParseInt(r.URL.Query().Get("sampleMB"), 10, 32)
		if err != nil || r.ContentLength != 0 || (mb != 25 && mb != 50 && mb != 100 && mb != 250) {
			return nil, 0, backup.ErrInvalid
		}
		src, size = rand.Reader, mb*1000000
	} else if r.Header.Get("Content-Type") != "application/octet-stream" || size < 16000000 || size > 500000000 {
		return nil, 0, backup.ErrInvalid
	}
	f, err := os.CreateTemp(dir, "speed-*")
	if err != nil {
		return nil, 0, err
	}
	if _, err = io.CopyN(f, sampleReader{r.Context(), src}, size); err != nil {
		discardSample(f)
		return nil, 0, err
	}
	return f, size, nil
}

func (d *Server) uploadBenchmark(w http.ResponseWriter, r *http.Request) {
	if d.accounts == nil {
		respond(w, 400, map[string]string{"error": "ทดสอบการอัปโหลดได้ในโหมด Telegram"})
		return
	}
	if !d.uploadGate.TryLock() {
		respond(w, 409, map[string]string{"error": "มีงานอัปโหลดหรือการทดสอบอื่นอยู่"})
		return
	}
	defer d.uploadGate.Unlock()
	if d.jobs.busy() {
		respond(w, 409, map[string]string{"error": "รอให้คิวอัปโหลดจาก URL เสร็จก่อน"})
		return
	}
	probe, err := d.accounts.NewUploadProbe(r.Context(), d.uploadTarget)
	if err != nil {
		failure(w, err)
		return
	}
	sample, size, err := speedSample(r, d.staging)
	if err != nil {
		if errors.Is(err, backup.ErrInvalid) {
			respond(w, 400, map[string]string{"error": "เลือกไฟล์ขนาด 16–500 MB หรือขนาดตัวอย่างที่กำหนด"})
		} else {
			respond(w, 500, map[string]string{"error": "เตรียมไฟล์ทดสอบไม่ได้ ตรวจไฟล์และพื้นที่ว่างใน Worker"})
		}
		return
	}
	defer discardSample(sample)
	w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
	w.Header().Set("X-Accel-Buffering", "no")
	enc := json.NewEncoder(w)
	notify := func(e any) error {
		if err := enc.Encode(e); err != nil {
			return err
		}
		return http.NewResponseController(w).Flush()
	}
	if notify(map[string]any{"stage": "ready", "size": size, "dc": probe.DC, "media": probe.Media, "account": probe.Account}) != nil {
		return
	}
	err = compareUploads(r.Context(), sample, size, probe.Run, func(e speedEvent) error { return notify(e) })
	if r.Context().Err() != nil {
		return
	}
	if err != nil {
		_, message := failureDetails(err)
		_ = notify(map[string]string{"error": message})
		return
	}
	_ = notify(map[string]string{"stage": "complete"})
}
