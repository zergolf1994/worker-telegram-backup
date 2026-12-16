package dashboard

import (
	"encoding/hex"
	"net/http"
	"sync"
	"time"
)

// A browser may see a reset instead of the HTTP error if Telegram rejects an
// upload before the request body is consumed. Keep a bounded receipt that can
// be fetched over another connection, without retaining file or account data.
type uploadKey struct{ route, id string }
type uploadResult struct {
	State string `json:"state"`
	Error string `json:"error,omitempty"`
	code  int
}

type uploadResults struct {
	mu     sync.Mutex
	active map[uploadKey]bool
	recent [128]struct {
		key     uploadKey
		result  uploadResult
		expires time.Time
	}
	next int
}

func validUploadID(id string) bool {
	if len(id) != 32 {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}

func (s *uploadResults) lookup(key uploadKey, now time.Time) (uploadResult, bool) {
	if s.active[key] {
		return uploadResult{State: "pending", code: http.StatusConflict, Error: "Worker กำลังทำงานนี้อยู่ กรุณาตรวจรายการก่อนส่งอีกครั้ง"}, true
	}
	for i := range s.recent {
		entry := &s.recent[i]
		if entry.key == key && entry.expires.After(now) {
			return entry.result, true
		}
	}
	return uploadResult{}, false
}

func (s *uploadResults) find(key uploadKey, now time.Time) (uploadResult, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lookup(key, now)
}

// Browsers can automatically replay a POST if the connection closes early.
func (s *uploadResults) start(key uploadKey, now time.Time) (uploadResult, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, ok := s.lookup(key, now); ok {
		return existing, true
	}
	if s.active == nil {
		s.active = make(map[uploadKey]bool)
	}
	s.active[key] = true
	return uploadResult{}, false
}
func (s *uploadResults) finish(key uploadKey, result uploadResult, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.active, key)
	entry := &s.recent[s.next]
	entry.key, entry.result, entry.expires = key, result, now.Add(2*time.Minute)
	s.next = (s.next + 1) % len(s.recent)
}

func (d *Server) uploadResult(w http.ResponseWriter, r *http.Request) {
	key := uploadKey{route: d.routeKey(), id: r.Header.Get("X-Upload-ID")}
	if validUploadID(key.id) {
		if result, ok := d.uploads.find(key, time.Now()); ok {
			respond(w, 200, result)
			return
		}
	}
	respond(w, 404, map[string]string{"error": "ไม่พบผลอัปโหลด"})
}
