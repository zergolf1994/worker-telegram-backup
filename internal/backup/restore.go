package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"

	"golang.org/x/sync/errgroup"
)

// PartProgress receives the 1-based part number and its absolute byte count.
// Parts can report concurrently. A zero count marks the start of a read.
type PartProgress func(number int, done int64) error

// RestoreFile stages into a new empty file. Disjoint offsets are computed from
// the manifest, even when today's configured upload size has changed.
func (s *Service) RestoreFile(ctx context.Context, id string, number int, dst *os.File, parallel int, progress PartProgress) error {
	ctx, err := s.begin(ctx, DownloadJob)
	if err != nil {
		return err
	}
	f, err := s.openRestore(ctx, id, number)
	if err != nil {
		return err
	}
	defer s.endRead(id)
	return restoreFile(ctx, s.store, f, number, dst, parallel, progress)
}

func restoreFile(ctx context.Context, store Store, f File, number int, dst *os.File, parallel int, progress PartProgress) error {
	if parallel < 1 {
		return ErrInvalid
	}
	if number != 0 || parallel == 1 || len(f.Parts) == 1 {
		return restoreOrdered(ctx, store, f, number, dst, progress)
	}

	group, reads := errgroup.WithContext(ctx)
	group.SetLimit(min(parallel, len(f.Parts)))
	var offset int64
	for i, p := range f.Parts {
		if reads.Err() != nil {
			break
		}
		start := offset
		offset += p.Size
		group.Go(func() error {
			return readPart(reads, store, f, i, io.NewOffsetWriter(dst, start), progress)
		})
	}
	if err := group.Wait(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	// Hash the assembled bytes in file order; part digests cannot be combined.
	hash := sha256.New()
	written, err := io.Copy(&restoreWriter{ctx: ctx, dst: hash}, io.NewSectionReader(dst, 0, f.Size))
	if err != nil {
		return err
	}
	if written != f.Size || hex.EncodeToString(hash.Sum(nil)) != f.SHA256 {
		return ErrIntegrity
	}
	return ctx.Err()
}

func readPart(ctx context.Context, store Store, f File, index int, dst io.Writer, progress PartProgress) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	part := f.Parts[index]
	number := index + 1
	if progress != nil {
		if err := progress(number, 0); err != nil {
			return err
		}
	}
	piece := sha256.New()
	out := &restoreWriter{ctx: ctx, dst: io.MultiWriter(dst, piece), number: number, progress: progress}
	bounded := &boundedWriter{dst: out, left: part.Size}
	if err := store.Get(ctx, f.Channel, partKey(f.ID, number), part.MessageID, bounded); err != nil {
		return fmt.Errorf("read part %d: %w", number, err)
	}
	if bounded.left != 0 || hex.EncodeToString(piece.Sum(nil)) != part.SHA256 {
		return ErrIntegrity
	}
	return ctx.Err()
}

type restoreWriter struct {
	ctx      context.Context
	dst      io.Writer
	number   int
	done     int64
	progress PartProgress
}

func (w *restoreWriter) Write(p []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := w.dst.Write(p)
	if err == nil && n > 0 && w.progress != nil {
		w.done += int64(n)
		err = w.progress(w.number, w.done)
	}
	return n, err
}
