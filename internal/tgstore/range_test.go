package tgstore

import (
	"bytes"
	"context"
	"testing"

	"github.com/gotd/td/telegram/downloader"
	"github.com/gotd/td/tg"
)

type mockFile struct {
	downloader.Client
	offsets []int64
	data    []byte
}

func (m *mockFile) UploadGetFile(ctx context.Context, req *tg.UploadGetFileRequest) (tg.UploadFileClass, error) {
	m.offsets = append(m.offsets, req.Offset)
	end := min(req.Offset+int64(req.Limit), int64(len(m.data)))
	return &tg.UploadFile{Bytes: m.data[req.Offset:end], Type: &tg.StorageFileMp4{}}, nil
}

func TestTelegramSlice(t *testing.T) {
	const block = 512 * 1024
	m := &mockFile{data: make([]byte, 3*block+17)}
	for i := range m.data {
		m.data[i] = byte(i % 251)
	}
	for _, v := range []struct {
		offset, length int64
		calls          int
	}{{block + 31, 12, 1}, {2*block - 5, 10, 2}, {3 * block, 17, 1}, {0, 1, 1}} {
		m.offsets = nil
		b := downloader.NewDownloader().Download(m, &tg.InputDocumentFileLocation{})
		var dst bytes.Buffer
		if err := streamSlice(context.Background(), b, v.offset, v.length, &dst); err != nil {
			t.Fatal(err)
		}
		if len(m.offsets) != v.calls || m.offsets[0] != v.offset/block*block || !bytes.Equal(dst.Bytes(), m.data[v.offset:v.offset+v.length]) {
			t.Fatal(v, m.offsets, dst.Len())
		}
	}
}
