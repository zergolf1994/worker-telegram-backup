package backup

import (
	"context"
	"errors"
	"os"
	"sync"
	"time"
)

type Profile struct {
	Name    string `json:"name"`
	Parts   int    `json:"parts"`
	Threads int    `json:"threads"`
}

func BenchmarkProfiles() []Profile {
	return []Profile{{"A", 1, 3}, {"B", 3, 1}, {"C", 3, 2}, {"D", 3, 3}}
}

type BenchmarkEvent struct {
	Profile
	Stage          string  `json:"stage"`
	Done           int64   `json:"done"`
	Total          int64   `json:"total"`
	Seconds        float64 `json:"seconds"`
	BytesPerSecond float64 `json:"bytesPerSecond"`
}

var ErrBenchmarkBusy = errors.New("a speed test is already running")

func (s *Service) DownloadLimit() int {
	if provider, ok := s.store.(interface{ DownloadLimit() int }); ok {
		return provider.DownloadLimit()
	}
	return 0
}

// Benchmark holds one read lease across the four rounds. No changes are
// made to the store's defaults and no download ticket is created.
func (s *Service) Benchmark(ctx context.Context, id, dir string, emit func(BenchmarkEvent) error) error {
	if !s.benchmark.TryLock() {
		return errors.Join(ErrBusy, ErrBenchmarkBusy)
	}
	defer s.benchmark.Unlock()
	ctx, err := s.begin(ctx, DownloadJob)
	if err != nil {
		return err
	}
	f, err := s.openRead(id)
	if err != nil {
		return err
	}
	defer s.endRead(id)
	for _, p := range BenchmarkProfiles() {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := s.measure(ctx, f, dir, p, emit); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) measure(ctx context.Context, f File, dir string, p Profile, emit func(BenchmarkEvent) error) (err error) {
	store := s.store
	if source, ok := store.(interface{ WithDownloadThreads(int) Store }); ok {
		store = source.WithDownloadThreads(p.Threads)
	}
	e := BenchmarkEvent{Profile: p, Total: f.Size, Stage: "checking"}
	if emit != nil {
		if err := emit(e); err != nil {
			return err
		}
	}
	start := time.Now()
	if err := s.checkParts(ctx, f, 0); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "benchmark-*")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.Remove(tmp.Name())) }()
	report := func(stage string) error {
		if emit == nil {
			return nil
		}
		e.Stage = stage
		e.Seconds = max(time.Since(start).Seconds(), 1e-9)
		e.BytesPerSecond = float64(e.Done) / e.Seconds
		return emit(e)
	}
	counts := make([]int64, len(f.Parts))
	var mu sync.Mutex
	var last time.Time
	tick := func(n int, done int64) error {
		mu.Lock()
		defer mu.Unlock()
		e.Done += done - counts[n-1]
		counts[n-1] = done
		if e.Done == f.Size {
			return report("verifying")
		}
		if time.Since(last) < 400*time.Millisecond {
			return nil
		}
		last = time.Now()
		return report("reading")
	}
	err = restoreFile(ctx, store, f, 0, tmp, p.Parts, tick)
	closeErr := tmp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if e.Done != f.Size {
		return ErrIntegrity
	}
	return report("verified")
}
