package backup

import "context"

type Job string

const (
	UploadJob   Job = "upload"
	DownloadJob Job = "download"
	ReindexJob  Job = "reindex"
	StreamJob   Job = "stream"
	DeleteJob   Job = "delete"
)

type uploader struct {
	id   int64
	name string
}
type uploaderKey struct{}

func WithUploader(ctx context.Context, id int64, name string) context.Context {
	return context.WithValue(ctx, uploaderKey{}, uploader{id, name})
}

// Begin runs once, before any side effects, even for multipart transfers.
func (s *Service) begin(ctx context.Context, job Job) (context.Context, error) {
	if worker, ok := s.store.(interface {
		Begin(context.Context, Job) (context.Context, error)
	}); ok {
		return worker.Begin(ctx, job)
	}
	return ctx, nil
}
