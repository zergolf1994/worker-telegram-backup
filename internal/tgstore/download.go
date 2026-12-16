package tgstore

import (
	"context"
	"io"
	"sync/atomic"

	"github.com/gotd/td/telegram/downloader"
)

// gotd.Parallel delivers blocks at absolute offsets. Reorder one bounded
// window at a time so both SHA-256 hashes still see a sequential stream.
func downloadDocument(ctx context.Context, b *downloader.Builder, size int64, threads int, dst io.Writer) error {
	if size <= 0 {
		return io.ErrUnexpectedEOF
	}
	const block = 512 << 10 // gotd's default request size
	if threads <= 1 || size <= block {
		_, err := b.WithSize(size).Stream(ctx, dst)
		return err
	}
	// Two rounds of requests, at most 4 MiB with the configured limit.
	buf := make([]byte, min(int64(2*threads*block), size))
	for pos := int64(0); pos < size; {
		if err := ctx.Err(); err != nil {
			return err
		}
		end := min(pos+int64(len(buf)), size)
		win := downloadWindow{at: pos, data: buf[:end-pos]}
		if _, err := b.WithThreads(threads).WithOffset(pos).WithSize(end).Parallel(ctx, &win); err != nil {
			return err
		}
		if win.count.Load() != end-pos {
			return io.ErrUnexpectedEOF
		}
		n, err := dst.Write(win.data)
		if err != nil {
			return err
		}
		if n != len(win.data) {
			return io.ErrShortWrite
		}
		pos = end
	}
	return nil
}

type downloadWindow struct {
	at    int64
	data  []byte
	count atomic.Int64
}

func (w *downloadWindow) WriteAt(data []byte, offset int64) (int, error) {
	start := offset - w.at
	if start < 0 || start > int64(len(w.data)-len(data)) {
		return 0, io.ErrUnexpectedEOF
	}
	n := copy(w.data[start:], data)
	w.count.Add(int64(n))
	return n, nil
}
