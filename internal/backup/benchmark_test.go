package backup

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// Track actual reads and reject overlapping profiles or altered defaults.
type trackedStore struct {
	Local
	threads int
	record  *readLog
}
type readLog struct {
	mu      sync.Mutex
	threads []int
	active  int
}

func (s trackedStore) WithDownloadThreads(n int) Store { s.threads = n; return s }
func (s trackedStore) Get(ctx context.Context, channel, key string, id int64, dst io.Writer) error {
	s.record.mu.Lock()
	s.record.threads = append(s.record.threads, s.threads)
	s.record.active++
	s.record.mu.Unlock()
	defer func() { s.record.mu.Lock(); s.record.active--; s.record.mu.Unlock() }()
	return s.Local.Get(ctx, channel, key, id, dst)
}

func TestBenchmarkSameFileFourRounds(t *testing.T) {
	root := t.TempDir()
	store := trackedStore{Local: Local{Root: root + "/objects"}, threads: 4, record: new(readLog)}
	s, err := Open(root+"/index", store, 4)
	if err != nil {
		t.Fatal(err)
	}
	f, err := s.Upload(t.Context(), "source", "test.mp4", 10, strings.NewReader("0123456789"))
	if err != nil {
		t.Fatal(err)
	}
	var results []BenchmarkEvent
	err = s.Benchmark(t.Context(), f.ID, root, func(e BenchmarkEvent) error {
		if e.Stage == "verified" {
			if store.record.active != 0 || e.Done != 10 || e.Total != 10 || e.Seconds <= 0 || e.BytesPerSecond != 10/e.Seconds {
				t.Errorf("bad measurement %+v", e)
			}
			results = append(results, e)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 4 {
		t.Fatalf("results %v", results)
	}
	for i, want := range [][2]int{{1, 3}, {3, 1}, {3, 2}, {3, 3}} {
		r := results[i]
		if r.Name != string("ABCD"[i]) || r.Parts != want[0] || r.Threads != want[1] {
			t.Fatal(r)
		}
	}
	if err := s.Restore(t.Context(), f.ID, 1, io.Discard); err != nil {
		t.Fatal(err)
	}
	if len(store.record.threads) != 13 {
		t.Fatal(store.record.threads)
	}
	for i, n := range []int{3, 3, 3, 1, 1, 1, 2, 2, 2, 3, 3, 3, 4} {
		if store.record.threads[i] != n {
			t.Fatal(store.record.threads)
		}
	}
	if tmp, _ := filepath.Glob(root + "/benchmark-*"); len(tmp) > 0 {
		t.Fatal(tmp)
	}
}

func TestBenchmarkCancelAndPreflight(t *testing.T) {
	root := t.TempDir()
	s, err := Open(root+"/index", Local{Root: root + "/objects"}, 4)
	if err != nil {
		t.Fatal(err)
	}
	f, err := s.Upload(t.Context(), "source", "clip.mp4", 10, strings.NewReader("abcdefghij"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err = s.Benchmark(ctx, f.ID, root, func(e BenchmarkEvent) error {
		if e.Done > 0 {
			if !errors.Is(s.Delete(t.Context(), f.ID), ErrBusy) {
				t.Error("delete while testing")
			}
			if !errors.Is(s.Benchmark(t.Context(), f.ID, root, nil), ErrBusy) {
				t.Error("two benchmarks")
			}
			cancel()
		}
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := os.Remove(root + "/objects/source/" + f.ID + ".00002"); err != nil {
		t.Fatal(err)
	}
	err = s.Benchmark(t.Context(), f.ID, root, func(e BenchmarkEvent) error {
		if e.Done != 0 {
			t.Error("read incomplete file")
		}
		return nil
	})
	var problem *PartCheckError
	if !errors.As(err, &problem) || len(problem.Missing) != 1 || problem.Missing[0] != 2 {
		t.Fatal(err)
	}
	if tmp, _ := filepath.Glob(root + "/benchmark-*"); len(tmp) > 0 {
		t.Fatal(tmp)
	}
}
