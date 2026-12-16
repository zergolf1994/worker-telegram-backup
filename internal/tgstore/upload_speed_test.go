package tgstore

import (
	"bytes"
	"context"
	"errors"
	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"sync/atomic"
	"testing"
	"worker-telegram-backup/internal/backup"
	"worker-telegram-backup/internal/config"
)

func TestUploadLimitsAndCancellation(t *testing.T) {
	settings := config.UploadSettings{UploadThreads: 8, UploadConnections: 16, UploadParallelParts: 4, UploadMaxThreads: 12}
	m := NewManager(t.Context(), config.Config{UploadSettings: settings}, nil)
	defer m.Close()
	r := route{manager: m}
	width, threads, _ := r.UploadPlan(8)
	if width != 4 || threads != 3 {
		t.Fatal("wrong concurrency", width, threads)
	}
	if !m.uploadSlots.TryAcquire(12) || m.uploadSlots.TryAcquire(1) {
		t.Fatal("wrong worker-wide limit")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := r.StagePart(ctx, "source", "k", "n", 1, bytes.NewReader([]byte{1}), threads); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	m.uploadSlots.Release(12)
	pool := &testDCPool{}
	_, release, err := openUploadDC(t.Context(), backup.UploadTarget{DC: 5}, 5, nil, func(_ context.Context, id int, n int64) (telegram.CloseInvoker, error) {
		if n != 12 || id != 5 {
			t.Fatal("pool size", n, id)
		}
		return pool, nil
	}, nil, 12)
	if err != nil {
		t.Fatal(err)
	}
	release()
	if !pool.closed {
		t.Fatal("open upload pool")
	}
}

func TestUploadSpeedUsesTemporaryPartsOnly(t *testing.T) {
	src := bytes.Repeat([]byte{9}, 16000000)
	for _, n := range []int{3, 8, 16, 24} {
		var sent atomic.Int64
		pool := &testDCPool{}
		pool.InvokeFunc = func(ctx context.Context, in bin.Encoder, out bin.Decoder) error {
			req, ok := in.(*tg.UploadSaveBigFilePartRequest)
			if !ok {
				t.Errorf("unexpected Telegram call %T", in)
				return errors.New("unexpected publish")
			}
			sent.Add(int64(len(req.Bytes)))
			out.(*tg.BoolBox).Bool = &tg.BoolTrue{}
			return nil
		}
		p := UploadProbe{DC: 5, open: func(_ context.Context, dc int, size int64) (telegram.CloseInvoker, error) {
			if dc != 5 || int(size) != n {
				t.Fatal(dc, size)
			}
			return pool, nil
		}}
		var ack int64
		err := p.Run(t.Context(), n, int64(len(src)), bytes.NewReader(src), func(v int64) error { ack = v; return nil })
		if err != nil || !pool.closed || sent.Load() != int64(len(src)) || ack != sent.Load() {
			t.Fatal(n, err, sent.Load(), ack)
		}
	}
}
func TestUploadProbeCancelAndMigration(t *testing.T) {
	p := UploadProbe{DC: 4, open: func(context.Context, int, int64) (telegram.CloseInvoker, error) {
		return nil, tgerr.New(303, "USER_MIGRATE_5")
	}}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := p.Run(ctx, 8, 1, bytes.NewReader([]byte{1}), nil); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := p.Run(t.Context(), 8, 1, bytes.NewReader([]byte{1}), nil); !tgerr.Is(err, "USER_MIGRATE") {
		t.Fatal(err)
	}
}
