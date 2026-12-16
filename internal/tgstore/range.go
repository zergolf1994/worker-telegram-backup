package tgstore

import (
	"context"
	"io"

	"github.com/gotd/td/telegram/downloader"
)

// GetRange refreshes the document reference once for each touched part. gotd's
// Download handles file DC redirects as it does for a regular restore.
func (s *Store) GetRange(ctx context.Context, channel, key string, id, offset, length int64, dst io.Writer) error {
	doc, err := s.document(ctx, channel, key, id)
	if err != nil {
		return err
	}
	if offset < 0 || length < 1 || length > doc.Size-offset {
		return io.ErrUnexpectedEOF
	}
	return streamSlice(ctx, s.client.Download(doc.AsInputDocumentFileLocation("")), offset, length, dst)
}

// WithOffset must be aligned to gotd's default block size. WithSize stops the
// downloader after the last relevant block, which may contain excess bytes.
func streamSlice(ctx context.Context, b *downloader.Builder, offset, length int64, dst io.Writer) error {
	const block = 512 * 1024
	start := offset / block * block
	w := &sliceWriter{dst: dst, skip: offset - start, left: length}
	_, err := b.WithOffset(start).WithSize(offset+length).Stream(ctx, w)
	if err != nil {
		return err
	}
	if w.left != 0 {
		return io.ErrUnexpectedEOF
	}
	return nil
}

type sliceWriter struct {
	dst        io.Writer
	skip, left int64
}

func (w *sliceWriter) Write(data []byte) (int, error) {
	skip := min(w.skip, int64(len(data)))
	w.skip -= skip
	take := min(int64(len(data))-skip, w.left)
	if take > 0 {
		n, err := w.dst.Write(data[skip : skip+take])
		w.left -= int64(n)
		if err != nil {
			return int(skip) + n, err
		}
		if int64(n) != take {
			return int(skip) + n, io.ErrShortWrite
		}
	}
	return len(data), nil
}
