package tgstore

import (
	"context"
	"errors"
	"io"
	"sync"

	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/uploader"
	"github.com/gotd/td/tg"

	"worker-telegram-backup/internal/backup"
)

// UploadProbe pins one authorized worker and endpoint for all four rounds.
// It never imports the temporary upload into a chat or the backup catalog.
type UploadProbe struct {
	Account string
	DC      int
	Media   bool
	open    openPool
	watch   telegram.Middleware
	ready   func(context.Context) error
}

func (m *Manager) NewUploadProbe(ctx context.Context, target backup.UploadTarget) (*UploadProbe, error) {
	if !target.Valid() {
		return nil, backup.ErrInvalid
	}
	r := route{manager: m, settings: m.Selected()}
	pinnedCtx, err := r.begin(ctx, backup.UploadJob, target.DC)
	if err != nil {
		return nil, err
	}
	st, err := r.resolve(pinnedCtx, backup.UploadJob)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	name := pinnedCtx.Value(pinKey{}).(pinned).user.account.Name
	m.mu.Unlock()
	p := &UploadProbe{Account: name, DC: target.DC, Media: target.MediaOnly, open: st.client.DC, watch: st.watch}
	if target.DC == 0 {
		p.DC = st.CurrentDC()
		for _, o := range st.client.Config().DCOptions {
			if o.ID == p.DC && o.MediaOnly && !o.CDN {
				p.Media = true
				break
			}
		}
	}
	if p.DC <= 0 {
		return nil, backup.ErrNoDC
	}
	if p.Media {
		p.open = st.client.MediaOnly
	}
	p.ready = func(ctx context.Context) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		current, err := r.resolve(pinnedCtx, backup.UploadJob)
		if err != nil {
			return err
		}
		if current.client != st.client {
			return ErrOffline
		}
		return nil
	}
	return p, nil
}

type probeProgress struct {
	mu     sync.Mutex
	done   int64
	report func(int64) error
}

func (p *probeProgress) Chunk(ctx context.Context, s uploader.ProgressState) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if s.Uploaded <= p.done {
		return ctx.Err()
	}
	p.done = s.Uploaded
	if p.report != nil {
		return p.report(s.Uploaded)
	}
	return ctx.Err()
}

// Use a fresh pool per round so the saved limit and a previous round's warm
// TCP connections do not bias the comparison. Stop at upload.save*FilePart.
func (p *UploadProbe) Run(ctx context.Context, n int, size int64, src io.Reader, report func(int64) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if p.ready != nil {
		if err := p.ready(ctx); err != nil {
			return err
		}
	}
	if n < 1 || n > 32 || size < 1 {
		return backup.ErrInvalid
	}
	target := &dcUpload{id: p.DC, mediaOnly: p.Media}
	pool, err := p.open(ctx, p.DC, int64(n))
	if err != nil {
		return target.failure("เชื่อมต่อ", err)
	}
	defer pool.Close()
	var inv tg.Invoker = pool
	if p.watch != nil {
		inv = p.watch.Handle(inv)
	}
	tracker := &probeProgress{report: report}
	up := uploader.NewUploader(tg.NewClient(inv)).WithThreads(n).WithProgress(tracker)
	_, err = up.Upload(ctx, uploader.NewUpload("upload-test.bin", src, size))
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return context.Canceled
		}
		return target.failure("ทดสอบอัปโหลด", err)
	}
	if tracker.done != size {
		return io.ErrUnexpectedEOF
	}
	return nil
}
