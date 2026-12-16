package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"worker-telegram-backup/internal/backup"
)

type uploadTestKey struct{}
type targetStore struct {
	backup.Local
	opened, closed, puts atomic.Int32
	reject               bool
	expectMedia          bool
}

func (s *targetStore) BeginUploadDC(ctx context.Context, target backup.UploadTarget) (context.Context, func(), error) {
	dc := target.DC
	s.opened.Add(1)
	if s.reject || dc != 4 || s.expectMedia != target.MediaOnly {
		return ctx, nil, errors.New("unavailable DC")
	}
	return context.WithValue(ctx, uploadTestKey{}, dc), func() { s.closed.Add(1) }, nil
}
func (s *targetStore) Put(ctx context.Context, c, k, n string, size int64, r io.Reader) (backup.Receipt, error) {
	if ctx.Value(uploadTestKey{}) != 4 {
		return backup.Receipt{}, errors.New("DC was not pinned")
	}
	s.puts.Add(1)
	rec, err := s.Local.Put(ctx, c, k, n, size, r)
	rec.DCID = 4
	if strings.HasSuffix(k, ".00002") {
		rec.DCID = 5
	}
	return rec, err
}
func testTargetServer(t *testing.T) (*Server, *targetStore, string) {
	t.Helper()
	root := t.TempDir()
	st := &targetStore{Local: backup.Local{Root: filepath.Join(root, "data")}}
	idx := filepath.Join(root, "index")
	service, err := backup.Open(idx, st, 4)
	if err != nil {
		t.Fatal(err)
	}
	d := New(service, "telegram", 4, root, 1)
	t.Cleanup(d.Close)
	return d, st, idx
}
func TestUploadDCSelection(t *testing.T) {
	d, st, idx := testTargetServer(t)
	res := request(d, "POST", "/api/files?name=test.mp4&channel=processed&uploadDC=4", []byte("12345678"))
	if res.Code != 201 || !strings.Contains(res.Body.String(), `"uploadDC":4`) {
		t.Fatal(res.Code, res.Body.String())
	}
	var f backup.File
	if json.Unmarshal(res.Body.Bytes(), &f) != nil || len(f.Parts) != 2 || f.Parts[0].DCID != 4 || f.Parts[1].DCID != 5 {
		t.Fatal(f)
	}
	if st.opened.Load() != 1 || st.closed.Load() != 1 || st.puts.Load() != 3 {
		t.Fatal("expected one scoped connection, two parts and manifest")
	}
	reopened, err := backup.Open(idx, st, 4)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(reopened.List())
	if !strings.Contains(string(raw), `"uploadDC":4`) {
		t.Fatal(string(raw))
	}
	rebuilt, err := backup.Open(filepath.Join(t.TempDir(), "rebuilt"), st, 4)
	if err != nil {
		t.Fatal(err)
	}
	if err = rebuilt.Reindex(t.Context()); err != nil {
		t.Fatal(err)
	}
	recovered, ok := rebuilt.Find(f.ID)
	if !ok || recovered.UploadDC != 4 || len(recovered.Parts) != 2 || recovered.Parts[1].DCID != 5 {
		t.Fatal(recovered)
	}
}
func TestUploadDCValidation(t *testing.T) {
	d, st, _ := testTargetServer(t)
	for _, v := range []string{"-1", "6", "4.5", "abc", "4&uploadDC=2"} {
		w := request(d, "POST", "/api/files?channel=source&name=x&uploadDC="+v, []byte("one"))
		if w.Code != 400 {
			t.Fatal(v, w.Code)
		}
	}
	local, _ := setup(t)
	if w := request(local, "POST", "/api/files?name=x&channel=source&uploadDC=4", []byte("one")); w.Code != 400 {
		t.Fatal(w.Code)
	}
	d.remote.Transport = remoteTransport(func(req *http.Request) (*http.Response, error) {
		t.Error("invalid dc contacted source")
		return nil, errors.New("invalid")
	})
	if w := remotePost(d, `{"url":"https://example.org/file","channel":"source","uploadDC":6}`, false); w.Code != 400 {
		t.Fatal(w.Code)
	}
	st.reject = true
	if w := request(d, "POST", "/api/files?channel=source&name=x&uploadDC=4", []byte("abc")); w.Code < 400 || st.puts.Load() != 0 || len(d.service.List()) != 0 {
		t.Fatal("unexpected fallback")
	}
}
func TestRemoteUploadDCSelection(t *testing.T) {
	d, st, _ := testTargetServer(t)
	d.remote.Transport = remoteTransport(func(r *http.Request) (*http.Response, error) { return remoteResponse(r, "abcdefgh", 8), nil })
	const payload = `{"url":"https://example.org/video.mp4","channel":"processed","uploadDC":4}`
	if w := remotePost(d, payload, true); w.Code != 200 || !strings.Contains(w.Body.String(), `"uploadDC":4`) {
		t.Fatal(w.Code, w.Body.String())
	}
	job := submitRemote(t, d, payload)
	waitJob(t, d, job.ID, "done")
	text := request(d, "GET", jobsURL, nil).Body.String()
	if !strings.Contains(text, `"uploadDC":4`) || !strings.Contains(text, `"storageDCs":[4,5]`) || st.closed.Load() != 2 {
		t.Fatal(text)
	}
}

func TestWorkerUploadRouteForBrowserAndURL(t *testing.T) {
	d, st, idx := testTargetServer(t)
	d.uploadTarget = backup.UploadTarget{DC: 4, MediaOnly: true}
	st.expectMedia = true
	w := request(d, "POST", "/api/files?name=test.mp4&channel=source", []byte("abcdefgh"))
	if w.Code != 201 || !strings.Contains(w.Body.String(), `"uploadMediaOnly":true`) {
		t.Fatal(w.Code, w.Body.String())
	}
	d.remote.Transport = remoteTransport(func(r *http.Request) (*http.Response, error) { return remoteResponse(r, "abcdefgh", 8), nil })
	const payload = `{"url":"https://example.org/movie.mp4","channel":"processed"}`
	if w = remotePost(d, payload, true); w.Code != 200 || !strings.Contains(w.Body.String(), `"uploadMediaOnly":true`) {
		t.Fatal(w.Code, w.Body.String())
	}
	job := submitRemote(t, d, payload)
	waitJob(t, d, job.ID, "done")
	jobs := request(d, "GET", jobsURL, nil).Body.String()
	if !strings.Contains(jobs, `"uploadMediaOnly":true`) || !strings.Contains(jobs, `"storageDCs":[4,5]`) {
		t.Fatal(jobs)
	}
	reopened, err := backup.Open(idx, st, 4)
	if err != nil || len(reopened.List()) != 3 {
		t.Fatal(err)
	}
	for _, file := range reopened.List() {
		if file.UploadDC != 4 || !file.UploadMediaOnly || file.Parts[1].DCID != 5 {
			t.Fatal(file)
		}
	}
}
