package backup

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// A browser may issue a new seek before the previous request stops.
// Reads can overlap, but a delete must not race any of them.
func (s *Service) openRead(id string) (File, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, ok := s.files[id]
	if !ok {
		return File{}, fs.ErrNotExist
	}
	if s.busy[id] {
		return File{}, ErrBusy
	}
	if f.State != "ready" {
		return File{}, ErrInvalid
	}
	s.readers[id]++
	return f, nil
}

func (s *Service) endRead(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.readers[id]--
	if s.readers[id] == 0 {
		delete(s.readers, id)
	}
}

// Stream maps an original-file byte interval onto the stored part sizes.
// Partial playback cannot provide the whole-file SHA-256 guarantee of Restore.
func (s *Service) Stream(ctx context.Context, id string, offset, length int64, dst io.Writer) error {
	ctx, err := s.begin(ctx, StreamJob)
	if err != nil {
		return err
	}
	f, err := s.openRead(id)
	if err != nil {
		return err
	}
	defer s.endRead(id)
	if offset < 0 || offset >= f.Size || length < 1 || length > f.Size-offset {
		return ErrInvalid
	}
	for i, p := range f.Parts {
		if offset >= p.Size {
			offset -= p.Size
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		n := min(p.Size-offset, length)
		out := &boundedWriter{dst: dst, left: n}
		if err := s.store.GetRange(ctx, f.Channel, partKey(id, i+1), p.MessageID, offset, n, out); err != nil {
			return fmt.Errorf("stream part %d: %w", i+1, err)
		}
		if out.left != 0 {
			return ErrIntegrity
		}
		length -= n
		if length == 0 {
			return nil
		}
		offset = 0
	}
	return ErrIntegrity
}

func (l Local) GetRange(ctx context.Context, channel, key string, id, offset, length int64, dst io.Writer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f, err := os.Open(filepath.Join(l.Root, channel, key))
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.CopyN(dst, io.NewSectionReader(f, offset, length), length)
	return err
}
