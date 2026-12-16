package dashboard

import (
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"worker-telegram-backup/internal/backup"
)

// Only media formats may be rendered inline on the dashboard origin.
var mediaTypes = map[string]string{
	".mp4": "video/mp4", ".m4v": "video/mp4", ".webm": "video/webm",
	".mkv": "video/x-matroska", ".mov": "video/quicktime", ".avi": "video/x-msvideo",
	".mp3": "audio/mpeg", ".m4a": "audio/mp4", ".aac": "audio/aac", ".wav": "audio/wav",
	".ogg": "audio/ogg", ".opus": "audio/ogg", ".flac": "audio/flac",
}

// Browsers seek with a single range. Suffix and open-ended ranges are supported.
func requestedBytes(header string, size int64) (offset, length int64, ok bool) {
	if header == "" {
		return 0, size, true
	}
	unit, value, found := strings.Cut(header, "=")
	if !found || !strings.EqualFold(unit, "bytes") {
		return 0, 0, false
	}
	left, right, found := strings.Cut(strings.TrimSpace(value), "-")
	if !found {
		return 0, 0, false
	}
	if left == "" {
		n, err := strconv.ParseUint(right, 10, 63)
		if err != nil || n == 0 {
			return 0, 0, false
		}
		length = min(size, int64(n))
		return size - length, length, true
	}
	start, err := strconv.ParseUint(left, 10, 63)
	if err != nil || start >= uint64(size) {
		return 0, 0, false
	}
	end := uint64(size - 1)
	if right != "" {
		last, err := strconv.ParseUint(right, 10, 63)
		if err != nil || last < start {
			return 0, 0, false
		}
		end = min(end, last)
	}
	return int64(start), int64(end - start + 1), true
}

// Wait for the first bytes before committing the HTTP status. Missing Telegram
// messages and authentication failures can still return a normal error.
type videoResponse struct {
	http.ResponseWriter
	status  int
	started bool
}

func (v *videoResponse) Write(p []byte) (int, error) {
	first := !v.started
	if first {
		v.WriteHeader(v.status)
		v.started = true
	}
	n, err := v.ResponseWriter.Write(p)
	if first && err == nil {
		if f, ok := v.ResponseWriter.(http.Flusher); ok {
			f.Flush()
		}
	}
	return n, err
}

func (d *Server) stream(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
		http.Error(w, "Local playback only", http.StatusForbidden)
		return
	}
	f, ok := d.service.Find(r.PathValue("id"))
	if !ok {
		failure(w, fs.ErrNotExist)
		return
	}
	if f.State != "ready" {
		failure(w, backup.ErrInvalid)
		return
	}
	media := mediaTypes[strings.ToLower(filepath.Ext(f.Name))]
	if media == "" {
		respond(w, http.StatusUnsupportedMediaType, map[string]string{"error": "ไฟล์นี้ไม่รองรับการเล่นในหน้าเว็บ"})
		return
	}
	h := w.Header()
	h.Set("Accept-Ranges", "bytes")
	etag := strconv.Quote(f.SHA256)
	h.Set("ETag", etag)
	span := r.Header.Get("Range")
	if ir := r.Header.Get("If-Range"); ir != "" && ir != etag && ir != f.Created.UTC().Format(http.TimeFormat) {
		span = ""
	}
	if r.Method == "HEAD" {
		span = ""
	}
	offset, length, ok := requestedBytes(span, f.Size)
	if !ok {
		h.Set("Content-Range", fmt.Sprintf("bytes */%d", f.Size))
		w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		return
	}
	out := &videoResponse{ResponseWriter: w, status: http.StatusOK}
	if span != "" {
		out.status = http.StatusPartialContent
		h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", offset, offset+length-1, f.Size))
	}
	h.Set("Content-Type", media)
	h.Set("Content-Length", strconv.FormatInt(length, 10))
	h.Set("Content-Disposition", "inline")
	h.Set("Last-Modified", f.Created.In(time.UTC).Format(http.TimeFormat))
	if r.Method == "HEAD" {
		w.WriteHeader(out.status)
		return
	}
	if err := d.service.Stream(r.Context(), f.ID, offset, length, out); err != nil && r.Context().Err() == nil {
		if !out.started {
			for _, key := range []string{"Content-Range", "Content-Length", "Content-Disposition", "ETag", "Last-Modified"} {
				h.Del(key)
			}
			failure(w, err)
			return
		}
		// Never append error text to a partially delivered media response.
		log.Printf("stream %s interrupted: %v", f.ID, err)
		panic(http.ErrAbortHandler)
	}
}
