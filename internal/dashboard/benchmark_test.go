package dashboard

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"worker-telegram-backup/internal/backup"
)

func TestBenchmarkHTTP(t *testing.T) {
	h, dir := setup(t)
	upload := request(h, "POST", "/api/files?channel=source&name=clip.mp4", []byte("0123456789"))
	var f backup.File
	if err := json.Unmarshal(upload.Body.Bytes(), &f); err != nil || upload.Code != 201 {
		t.Fatal(upload.Body.String())
	}
	path := "/api/files/" + f.ID + "/benchmark"
	if res := request(h, "GET", path, nil); res.Code == 200 {
		t.Fatal("GET must not start a benchmark")
	}
	res := request(h, "POST", path, nil)
	if res.Code != 200 || !res.Flushed || !strings.HasPrefix(res.Header().Get("Content-Type"), "application/x-ndjson") {
		t.Fatal(res.Code, res.Body.String())
	}
	var rounds []string
	var end bool
	var bytes int64
	dec := json.NewDecoder(res.Body)
	for dec.More() {
		var e struct {
			backup.BenchmarkEvent
			URL, Error string
			Complete   bool
		}
		if err := dec.Decode(&e); err != nil {
			t.Fatal(err)
		}
		if e.Error != "" || e.URL != "" || end {
			t.Fatalf("unexpected event %+v", e)
		}
		if e.Complete {
			end = true
			continue
		}
		if e.Stage == "checking" {
			bytes = 0
		}
		if e.Done < bytes || e.Done > 10 || e.Total != 10 {
			t.Fatal(e)
		}
		bytes = e.Done
		if e.Stage == "verified" {
			rounds = append(rounds, e.Name)
		}
	}
	if strings.Join(rounds, "") != "ABCD" || !end {
		t.Fatal(rounds, end)
	}
	if paths, _ := filepath.Glob(filepath.Join(dir, "benchmark-*")); len(paths) != 0 {
		t.Fatal(paths)
	}
	if err := os.Remove(filepath.Join(dir, "objects", "source", f.ID+".00002")); err != nil {
		t.Fatal(err)
	}
	fail := request(h, "POST", path, nil)
	if !strings.Contains(fail.Body.String(), ".002") || strings.Contains(fail.Body.String(), "verified") || strings.Contains(fail.Body.String(), "complete") {
		t.Fatal(fail.Body.String())
	}
	if missing := request(h, "POST", "/api/files/unknown/benchmark", nil); missing.Code != 404 {
		t.Fatal(missing.Code)
	}
}
