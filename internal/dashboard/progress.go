package dashboard

import (
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"worker-telegram-backup/internal/backup"
)

// Count each part independently. Serialize updates so JSON records and
// aggregate byte counts stay ordered even if the last part finishes first.
type restoreProgress struct {
	mu          sync.Mutex
	response    http.ResponseWriter
	done, total int64
	parts       []backup.Part
	active      map[int]*partMeter
}

type partMeter struct {
	start, last time.Time
	done        int64
}

type partUpdate struct {
	Number         int   `json:"number"`
	Done           int64 `json:"done"`
	Total          int64 `json:"total"`
	BytesPerSecond int64 `json:"bytesPerSecond"`
}

func (p *restoreProgress) report(part *partUpdate) error {
	if err := json.NewEncoder(p.response).Encode(map[string]any{"done": p.done, "total": p.total, "part": part}); err != nil {
		return err
	}
	return http.NewResponseController(p.response).Flush()
}

func (p *restoreProgress) update(number int, done int64) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	m := p.active[number]
	if m == nil {
		m = &partMeter{start: now}
		p.active[number] = m
	}
	size := p.parts[number-1].Size
	first := m.done == 0
	p.done += done - m.done
	m.done = done
	if !first && done < size && now.Sub(m.last) < 400*time.Millisecond {
		return nil
	}
	m.last = now
	if done == size {
		delete(p.active, number)
	}
	elapsed := max(now.Sub(m.start), time.Millisecond)
	return p.report(&partUpdate{Number: number, Done: done, Total: size, BytesPerSecond: int64(float64(done) / elapsed.Seconds())})
}
