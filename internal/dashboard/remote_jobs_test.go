package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"worker-telegram-backup/internal/config"
)

const jobsURL = "/api/files/remote/jobs"

type jobResult struct {
	ID, Stage, Name, Channel, Error, FileID string
	Done, Total, PartSize                   int64
}

func submitRemote(t *testing.T, d *Server, payload string) jobResult {
	t.Helper()
	ctx, disconnect := context.WithCancel(t.Context())
	defer disconnect() // the tab closes as soon as the Worker accepts
	r := httptest.NewRequestWithContext(ctx, "POST", "http://localhost/api/files/remote?background=1", strings.NewReader(payload))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	d.ServeHTTP(w, r)
	var job jobResult
	if w.Code != 202 || json.Unmarshal(w.Body.Bytes(), &job) != nil || job.ID == "" || strings.Contains(w.Body.String(), "never-store") {
		t.Fatal(w.Code, w.Body.String())
	}
	return job
}

func readJobs(t *testing.T, d *Server) []jobResult {
	t.Helper()
	w := request(d, "GET", jobsURL, nil)
	var out []jobResult
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || strings.Contains(w.Body.String(), "never-store") {
		t.Fatal(w.Code, w.Body.String())
	}
	return out
}

func waitJob(t *testing.T, d *Server, id, stage string) jobResult {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		for _, j := range readJobs(t, d) {
			if j.ID == id && j.Stage == stage {
				return j
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("want %s %s, got %+v", id, stage, readJobs(t, d))
	return jobResult{}
}

func TestBackgroundTabCloseAndReopen(t *testing.T) {
	release := make(chan struct{})
	d := remoteServer(t, func(req *http.Request) (*http.Response, error) {
		select {
		case <-req.Context().Done():
			return nil, req.Context().Err()
		case <-release:
			return remoteResponse(req, "abcdefghij", 10), nil
		case <-time.After(3 * time.Second):
			return nil, context.DeadlineExceeded
		}
	})
	first := submitRemote(t, d, remotePayload)
	waitJob(t, d, first.ID, "connecting")
	second := submitRemote(t, d, strings.Replace(remotePayload, "example.mp4", "next.mp4", 1))
	if j := waitJob(t, d, second.ID, "queued"); j.Name != "next.mp4" || j.Channel != "processed" {
		t.Fatal(j)
	}
	close(release)
	for _, id := range []string{first.ID, second.ID} {
		j := waitJob(t, d, id, "done")
		var data bytes.Buffer
		if j.Total != 10 || j.Done != 10 || j.PartSize != 4 || j.FileID == "" || d.service.Restore(t.Context(), j.FileID, 0, &data) != nil || data.String() != "abcdefghij" {
			t.Fatal(j, data.String())
		}
	}
	if got := len(d.service.List()); got != 2 {
		t.Fatal(got)
	}
	if w := request(d, "DELETE", jobsURL, nil); w.Code != 204 || len(readJobs(t, d)) != 0 || len(d.service.List()) != 2 {
		t.Fatal("history is separate from files", w.Code)
	}
}

func TestBackgroundCancelActiveAndQueued(t *testing.T) {
	d := remoteServer(t, func(req *http.Request) (*http.Response, error) {
		<-req.Context().Done()
		return nil, req.Context().Err()
	})
	a := submitRemote(t, d, remotePayload)
	b := submitRemote(t, d, strings.Replace(remotePayload, "example.mp4", "other.mp4", 1))
	waitJob(t, d, a.ID, "connecting")
	for _, id := range []string{b.ID, a.ID} {
		if w := request(d, "DELETE", jobsURL+"/"+id, nil); w.Code != 204 {
			t.Fatal(w.Code, w.Body.String())
		}
		waitJob(t, d, id, "cancelled")
	}
	if w := request(d, "DELETE", jobsURL+"/wrong", nil); w.Code != 404 || len(d.service.List()) != 0 {
		t.Fatal(w.Code)
	}
}

func TestBackgroundErrorDoesNotBlockNext(t *testing.T) {
	d := remoteServer(t, func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/example.mp4" {
			return remoteResponse(req, "short", 10), nil
		}
		return remoteResponse(req, "chunked", -1), nil
	})
	a := submitRemote(t, d, remotePayload)
	b := submitRemote(t, d, strings.Replace(remotePayload, "example.mp4", "good.mp4", 1))
	if j := waitJob(t, d, a.ID, "error"); j.Error == "" || j.FileID != "" {
		t.Fatal(j)
	}
	if j := waitJob(t, d, b.ID, "done"); j.Name != "good.mp4" || j.Total != 7 || len(d.service.List()) != 1 {
		t.Fatal(j)
	}
	if paths, _ := filepath.Glob(filepath.Join(d.staging, "remote-*")); len(paths) > 0 {
		t.Fatal("staging leaked", paths)
	}
}

func TestBackgroundBoundedQueueAndShutdown(t *testing.T) {
	d := remoteServer(t, func(req *http.Request) (*http.Response, error) {
		<-req.Context().Done()
		return nil, req.Context().Err()
	})
	for range maxRemoteJobs {
		submitRemote(t, d, remotePayload)
	}
	post := func(payload string) int {
		r := httptest.NewRequest("POST", "http://localhost/api/files/remote?background=1", strings.NewReader(payload))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		d.ServeHTTP(w, r)
		return w.Code
	}
	if post(strings.Replace(remotePayload, "93.184.216.34", "127.0.0.1", 1)) != 400 || post(remotePayload) != 429 {
		t.Fatal("target validation or queue limit bypassed")
	}
	if d.tryChangeRoute() {
		d.routes.Unlock()
		t.Fatal("allowed route change while busy")
	}
	if w := request(d, "DELETE", jobsURL, nil); w.Code != 204 || len(readJobs(t, d)) != maxRemoteJobs {
		t.Fatal("clearing history affected running jobs")
	}
	d.Close()
	if d.jobs.busy() || post(remotePayload) != 503 || !d.tryChangeRoute() {
		t.Fatal("queue did not shut down")
	}
	d.routes.Unlock()
	for _, j := range readJobs(t, d) {
		if j.Stage != "cancelled" {
			t.Fatal(j)
		}
	}
}

func TestBackgroundProtectsSettingsAndCleansStaging(t *testing.T) {
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	d, err := NewWorker(ctx, config.Config{Mode: "local", DataDir: t.TempDir(), PartSize: 1000000, DownloadParallelParts: 1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	d.remote.Transport = remoteTransport(func(req *http.Request) (*http.Response, error) {
		res := remoteResponse(req, "", -1)
		reader, writer := io.Pipe()
		res.Body = reader
		go func() {
			defer writer.Close()
			writer.Write(bytes.Repeat([]byte("data"), 1024))
			<-req.Context().Done()
		}()
		return res, nil
	})
	job := submitRemote(t, d, remotePayload)
	waitJob(t, d, job.ID, "fetching")
	req := httptest.NewRequest("POST", "http://localhost/api/config", strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	d.ServeHTTP(w, req)
	if w.Code != 409 {
		t.Fatal("settings not guarded", w.Code)
	}
	stop()
	waitJob(t, d, job.ID, "cancelled")
	if paths, _ := filepath.Glob(filepath.Join(d.staging, "remote-*")); len(paths) != 0 || len(d.service.List()) > 0 {
		t.Fatal("staging or file remained", paths)
	}
}
