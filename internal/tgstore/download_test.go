package tgstore

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/gotd/td/telegram/downloader"
	"github.com/gotd/td/tg"
)

// Hold block zero until a later block arrives. Single-flight reads cannot finish.
type reorderedFile struct {
	downloader.Client
	data []byte
	next chan struct{}
}

func (f *reorderedFile) UploadGetFile(ctx context.Context, r *tg.UploadGetFileRequest) (tg.UploadFileClass, error) {
	if f.next != nil {
		switch r.Offset {
		case 0:
			select {
			case <-f.next:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		case int64(r.Limit):
			close(f.next)
		}
	}
	start := min(r.Offset, int64(len(f.data)))
	end := min(r.Offset+int64(r.Limit), int64(len(f.data)))
	return &tg.UploadFile{Bytes: f.data[start:end], Type: &tg.StorageFileMp4{}}, nil
}
func (f *reorderedFile) builder() *downloader.Builder {
	return downloader.NewDownloader().Download(f, &tg.InputDocumentFileLocation{})
}

func TestDownloadDocument(t *testing.T) {
	data := make([]byte, (10<<20)+1234)
	for i := range data {
		data[i] = byte(i % 251)
	}
	for _, tc := range []struct {
		name          string
		size, threads int
	}{
		{"out-of-order", len(data), 3}, {"exact-blocks", 8 << 20, 2}, {"single", len(data), 1}, {"small", 100, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := &reorderedFile{data: data[:tc.size]}
			if tc.threads > 1 && tc.size > 512<<10 {
				m.next = make(chan struct{})
			}
			var out bytes.Buffer
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			if err := downloadDocument(ctx, m.builder(), int64(tc.size), tc.threads, &out); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(out.Bytes(), m.data) {
				t.Fatalf("corrupt output, got %d bytes", out.Len())
			}
		})
	}
}

func TestShortDownloadNeverCompletes(t *testing.T) {
	m := &reorderedFile{data: make([]byte, (1<<20)+9)}
	if err := downloadDocument(t.Context(), m.builder(), 2<<20, 3, io.Discard); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("expected short download, got %v", err)
	}
}

func TestParallelDownloadStopsOnCancel(t *testing.T) {
	m := &reorderedFile{data: make([]byte, 4<<20)}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var out bytes.Buffer
	if err := downloadDocument(ctx, m.builder(), int64(len(m.data)), 3, &out); !errors.Is(err, context.Canceled) || out.Len() != 0 {
		t.Fatalf("canceled transfer wrote %d bytes, error %v", out.Len(), err)
	}
}
