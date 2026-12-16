package backup

import (
	"context"
	"io"
	"strings"
	"testing"
)

type recordJobs struct {
	Local
	jobs []Job
}

func (r *recordJobs) Begin(ctx context.Context, j Job) (context.Context, error) {
	r.jobs = append(r.jobs, j)
	return WithUploader(ctx, 123, "Example"), nil
}
func TestJobOncePerOperation(t *testing.T) {
	r := &recordJobs{Local: Local{Root: t.TempDir()}}
	s, err := Open(t.TempDir(), r, 2)
	if err != nil {
		t.Fatal(err)
	}
	f, err := s.Upload(t.Context(), "processed", "test.mkv", 6, strings.NewReader("abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	if f.UploaderID != 123 || f.UploaderName != "Example" || len(f.Parts) != 3 {
		t.Fatal(f)
	}
	if err = s.Stream(t.Context(), f.ID, 0, f.Size, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err = s.Restore(t.Context(), f.ID, 0, io.Discard); err != nil {
		t.Fatal(err)
	}
	other, err := Open(t.TempDir(), r, 2)
	if err != nil {
		t.Fatal(err)
	}
	if err = other.Reindex(t.Context()); err != nil {
		t.Fatal(err)
	}
	if loaded, ok := other.Find(f.ID); !ok || loaded.UploaderID != 123 {
		t.Fatal("manifest lost uploader")
	}
	if err = s.Delete(t.Context(), f.ID); err != nil {
		t.Fatal(err)
	}
	want := []Job{UploadJob, StreamJob, DownloadJob, DownloadJob, DeleteJob}
	if len(r.jobs) != len(want) {
		t.Fatal(r.jobs)
	}
	for i, j := range want {
		if j != r.jobs[i] {
			t.Fatal(r.jobs)
		}
	}
}
