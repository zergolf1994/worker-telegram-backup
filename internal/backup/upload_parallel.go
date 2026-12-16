package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"sync"
)

// StagePart sends temporary Telegram bytes. Only PublishPart can create a
// channel message. The service calls it in order, then journals the receipt
// before publishing another part, including when uploads finish out of order.
type PublishPart func(context.Context) (Receipt, error)
type partStager interface {
	UploadPlan(count int) (width, threads int, dir string)
	StagePart(context.Context, string, string, string, int64, io.Reader, int) (PublishPart, error)
}
type pendingUpload struct {
	number  int
	part    Part
	publish PublishPart
	ready   chan struct{}
}

func (s *Service) sendParallel(ctx context.Context, f *File, partSize int64, src io.Reader, whole io.Writer, st partStager, width, threads int, dir string) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	pending := make([]*pendingUpload, 0, width)
	// A failure in a later staging worker must not interrupt a post that
	// is already in flight. Journal its receipt so rollback can remove it.
	publishCtx := ctx
	ctx, cancel := context.WithCancelCause(ctx)
	var group sync.WaitGroup
	defer func() { cancel(nil); group.Wait() }()
	publish := func() error {
		p := pending[0]
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-p.ready:
		}
		if err := context.Cause(ctx); err != nil {
			return err
		}
		receipt, err := p.publish(publishCtx)
		if err != nil {
			return fmt.Errorf("post part %d: %w", p.number, err)
		}
		p.part.MessageID, p.part.DCID = receipt.MessageID, receipt.DCID
		f.Parts = append(f.Parts, p.part)
		pending = pending[1:]
		return s.save(*f)
	}
	// Bound spool files and keep only one sequential reader (including HTTP
	// bodies and whole-file hashing). Never allocate a part-sized RAM buffer.
	for remaining, i := f.Size, 1; remaining > 0; i++ {
		if len(pending) == width {
			if err := publish(); err != nil {
				return err
			}
		}
		if err := context.Cause(ctx); err != nil {
			return err
		}
		length := min(remaining, partSize)
		piece := sha256.New()
		tmp, err := os.CreateTemp(dir, "upload-part-*")
		if err != nil {
			return err
		}
		cleanup := func() { tmp.Close(); os.Remove(tmp.Name()) }
		_, err = io.CopyN(io.MultiWriter(tmp, whole, piece), cancelReader{ctx, src}, length)
		if err == nil {
			_, err = tmp.Seek(0, io.SeekStart)
		}
		if err != nil {
			cleanup()
			return err
		}
		item := &pendingUpload{number: i, part: Part{Size: length, SHA256: hex.EncodeToString(piece.Sum(nil))}, ready: make(chan struct{})}
		pending = append(pending, item)
		name, key, channel := fmt.Sprintf("%s.%03d", f.Name, i), partKey(f.ID, i), f.Channel
		group.Go(func() {
			defer close(item.ready)
			defer cleanup()
			r := &io.LimitedReader{R: tmp, N: length}
			fn, e := st.StagePart(ctx, channel, key, name, length, r, threads)
			if e == nil && (r.N != 0 || fn == nil) {
				e = io.ErrUnexpectedEOF
			}
			if e != nil {
				cancel(fmt.Errorf("upload part %d: %w", item.number, e))
				return
			}
			item.publish = fn
		})
		remaining -= length
	}
	for len(pending) > 0 {
		if err := publish(); err != nil {
			return err
		}
	}
	return nil
}

type cancelReader struct {
	ctx context.Context
	src io.Reader
}

func (r cancelReader) Read(b []byte) (int, error) {
	if err := context.Cause(r.ctx); err != nil {
		return 0, err
	}
	return r.src.Read(b)
}
