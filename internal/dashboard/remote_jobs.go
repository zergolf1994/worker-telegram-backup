package dashboard

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"slices"
	"sync"
	"time"

	"worker-telegram-backup/internal/backup"
)

// Keep only a bounded set of status snapshots. Requests, signed URLs and
// credentials must never be part of a snapshot or persisted to the index.
const maxRemoteJobs = 20

type remoteStatus struct {
	Reencoded    bool   `json:"reencoded,omitempty"`
	Segments     int    `json:"segments,omitempty"`
	SegmentCount int    `json:"segmentCount,omitempty"`
	ID           string `json:"id"`
	Name         string `json:"name"`
	Channel      string `json:"channel"`
	PartSize     int64  `json:"partSize"`
	backup.UploadTarget
	StorageDCs []int      `json:"storageDCs,omitempty"`
	UnknownDCs int        `json:"unknownDCs,omitempty"`
	Stage      string     `json:"stage"`
	Done       int64      `json:"done"`
	Total      int64      `json:"total"`
	Rate       int64      `json:"bytesPerSecond,omitempty"`
	FileID     string     `json:"fileId,omitempty"`
	Error      string     `json:"error,omitempty"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
	route      string
}

type remoteJob struct {
	status     remoteStatus
	request    *http.Request
	cancel     context.CancelFunc
	stageStart time.Time
}

type remoteQueue struct {
	mu      sync.Mutex
	wg      sync.WaitGroup
	closed  bool
	pending []*remoteJob // first job is running, the rest wait in FIFO order
	history []remoteStatus
}

// Submission holds the normal route and configuration read locks. Writers
// check busy after taking the matching write lock, so the service and target
// cannot change between acknowledgement and the last job's cleanup.
func (q *remoteQueue) busy() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.pending) != 0
}

func (d *Server) enqueueRemote(w http.ResponseWriter, req *http.Request, channel string, partSize int64, target backup.UploadTarget) {
	parent := context.Background()
	if d.control != nil {
		parent = d.control.ctx
	}
	var nonce [16]byte
	rand.Read(nonce[:])
	status := remoteStatus{ID: hex.EncodeToString(nonce[:]), Name: remoteFilename(req.URL.Path),
		Channel: channel, PartSize: partSize, UploadTarget: target, Stage: "queued", route: d.routeKey()}
	q := &d.jobs
	q.mu.Lock()
	if q.closed || parent.Err() != nil {
		q.mu.Unlock()
		respond(w, 503, map[string]string{"error": "Worker กำลังหยุดทำงาน"})
		return
	}
	if len(q.pending) >= maxRemoteJobs {
		q.mu.Unlock()
		respond(w, 429, map[string]string{"error": "คิว URL เต็ม กรุณารอให้งานก่อนหน้าเสร็จ"})
		return
	}
	ctx, cancel := context.WithCancel(parent)
	q.pending = append(q.pending, &remoteJob{status: status, request: req.WithContext(ctx), cancel: cancel})
	if len(q.pending) == 1 {
		q.wg.Go(d.runRemoteJobs)
	}
	q.mu.Unlock()
	respond(w, http.StatusAccepted, status)
}

func (d *Server) runRemoteJobs() {
	q := &d.jobs
	for {
		q.mu.Lock()
		job := q.pending[0]
		ctx := job.request.Context()
		if ctx.Err() == nil {
			job.status.Stage = "connecting"
		}
		q.mu.Unlock()

		progress := remoteProgress{notify: func(e remoteEvent) error {
			q.mu.Lock()
			defer q.mu.Unlock()
			if err := ctx.Err(); err != nil {
				return err
			}
			if job.status.Stage != e.Stage {
				job.stageStart = time.Now()
			}
			job.status.Stage, job.status.Name = e.Stage, e.Name
			job.status.Done, job.status.Total = e.Done, e.Total
			job.status.Segments, job.status.SegmentCount = e.Segments, e.SegmentCount
			job.status.Reencoded = e.Reencoded
			return nil
		}}
		var fileID, problem string
		var stored []int
		var unknown int
		if ctx.Err() == nil {
			file, _, reason := d.transferRemote(job.request, job.status.Channel, job.status.PartSize, job.status.UploadTarget, &progress)
			fileID, problem = file.ID, reason
			for _, p := range file.Parts {
				if p.DCID <= 0 {
					unknown++
				} else if !slices.Contains(stored, p.DCID) {
					stored = append(stored, p.DCID)
				}
			}
			slices.Sort(stored)
		}
		q.mu.Lock()
		switch {
		case fileID != "": // A completed manifest takes precedence over a late cancel.
			job.status.Stage, job.status.FileID = "done", fileID
			job.status.StorageDCs, job.status.UnknownDCs = stored, unknown
		case ctx.Err() != nil:
			job.status.Stage = "cancelled"
		default:
			job.status.Stage, job.status.Error = "error", problem
		}
		q.finish(0)
		empty := len(q.pending) == 0
		q.mu.Unlock()
		if empty {
			return
		}
	}
}

// finish is called under q.mu after the source and temporary files are closed.
func (q *remoteQueue) finish(index int) {
	job := q.pending[index]
	job.cancel()
	q.pending = slices.Delete(q.pending, index, index+1)
	now := time.Now().UTC()
	job.status.FinishedAt = &now
	q.history = append(q.history, job.status)
	if len(q.history) > maxRemoteJobs {
		q.history = slices.Delete(q.history, 0, 1)
	}
}

func (d *Server) listRemoteJobs(w http.ResponseWriter, _ *http.Request) {
	route := d.routeKey()
	q := &d.jobs
	q.mu.Lock()
	out := make([]remoteStatus, 0, len(q.pending)+len(q.history))
	for _, job := range q.pending {
		s := job.status
		if !job.stageStart.IsZero() {
			if elapsed := time.Since(job.stageStart); elapsed >= 500*time.Millisecond {
				s.Rate = int64(float64(s.Done) / elapsed.Seconds())
			}
		}
		out = append(out, s)
	}
	for i := len(q.history) - 1; i >= 0; i-- {
		if s := q.history[i]; s.route == route {
			out = append(out, s)
		}
	}
	q.mu.Unlock()
	respond(w, 200, out)
}

func (d *Server) cancelRemoteJob(w http.ResponseWriter, r *http.Request) {
	if d.jobs.cancel(r.PathValue("job")) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	respond(w, 404, map[string]string{"error": "ไม่พบงานนี้ในคิว งานอาจเสร็จแล้ว"})
}

func (q *remoteQueue) cancel(id string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	for i, job := range q.pending {
		if job.status.ID != id {
			continue
		}
		if i == 0 {
			job.status.Stage = "cancelling"
			job.cancel()
		} else {
			job.status.Stage = "cancelled"
			q.finish(i)
		}
		return true
	}
	return false
}

func (d *Server) clearRemoteHistory(w http.ResponseWriter, _ *http.Request) {
	route := d.routeKey()
	q := &d.jobs
	q.mu.Lock()
	q.history = slices.DeleteFunc(q.history, func(s remoteStatus) bool { return s.route == route })
	q.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

func (q *remoteQueue) close() {
	q.mu.Lock()
	q.closed = true
	for _, j := range q.pending {
		j.cancel()
	}
	q.mu.Unlock()
	q.wg.Wait()
}
