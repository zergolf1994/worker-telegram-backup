package backup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type stagedTest struct {
	Local
	dir          string
	active, peak atomic.Int32
	posted       []string
	second       chan struct{}
	fail         int
}

func (s *stagedTest) UploadPlan(int) (int, int, string) { return 2, 4, s.dir }
func (s *stagedTest) StagePart(ctx context.Context, c, key, name string, n int64, r io.Reader, threads int) (PublishPart, error) {
	if threads != 4 {
		return nil, errors.New("wrong limit")
	}
	a := s.active.Add(1)
	defer s.active.Add(-1)
	for v := s.peak.Load(); v < a; v = s.peak.Load() {
		if s.peak.CompareAndSwap(v, a) {
			break
		}
	}
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	if strings.HasSuffix(name, ".001") {
		select {
		case <-s.second:
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Second * 2):
			return nil, errors.New("serial")
		}
	}
	if strings.HasSuffix(name, ".002") {
		close(s.second)
	}
	if strings.HasSuffix(name, fmt.Sprintf(".%03d", s.fail)) {
		return nil, errors.New("upload failed")
	}
	return func(ctx context.Context) (Receipt, error) {
		s.posted = append(s.posted, name)
		return s.Local.Put(ctx, c, key, name, n, bytes.NewReader(data))
	}, nil
}
func TestParallelUploadPublishesInOrder(t *testing.T) {
	for _, fail := range []int{0, 3} {
		st := &stagedTest{Local: Local{Root: t.TempDir()}, dir: t.TempDir(), second: make(chan struct{}), fail: fail}
		svc, err := Open(t.TempDir(), st, 4)
		if err != nil {
			t.Fatal(err)
		}
		data := []byte("11112222333344")
		f, err := svc.Upload(t.Context(), "source", "film", int64(len(data)), bytes.NewReader(data))
		if st.peak.Load() != 2 {
			t.Fatalf("concurrency=%d err=%v", st.peak.Load(), err)
		}
		entries, e := os.ReadDir(st.dir)
		if e != nil || len(entries) != 0 {
			t.Fatal("spool leak")
		}
		if fail != 0 {
			if err == nil || len(svc.List()) != 0 {
				t.Fatal("failed upload kept", err)
			}
			objects, _ := os.ReadDir(st.Root + "/source")
			if len(objects) != 0 {
				t.Fatal("orphaned parts")
			}
			continue
		}
		if err != nil || len(f.Parts) != 4 || f.SHA256 != fmt.Sprintf("%x", sha256.Sum256(data)) {
			t.Fatal(f, err)
		}
		var got bytes.Buffer
		for i, p := range f.Parts {
			if st.posted[i] != fmt.Sprintf("film.%03d", i+1) {
				t.Fatal(st.posted)
			}
			if err = st.Get(t.Context(), "source", partKey(f.ID, i+1), p.MessageID, &got); err != nil {
				t.Fatal(err)
			}
		}
		if !bytes.Equal(data, got.Bytes()) {
			t.Fatal("reordered", got.String())
		}
	}
}
