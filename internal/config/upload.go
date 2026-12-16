package config

import "errors"

// UploadSettings separates each document's concurrency from the worker-wide budget.
type UploadSettings struct {
	UploadThreads       int
	UploadConnections   int
	UploadParallelParts int
	UploadMaxThreads    int
}

func DefaultUploadSettings() UploadSettings {
	return UploadSettings{UploadThreads: 3, UploadConnections: 3, UploadParallelParts: 1, UploadMaxThreads: 24}
}
func (u UploadSettings) Effective() UploadSettings {
	if u == (UploadSettings{}) {
		return DefaultUploadSettings()
	}
	return u
}
func (u UploadSettings) ValidateUpload() error {
	if u.UploadThreads < 1 || u.UploadThreads > 32 || u.UploadConnections < 1 || u.UploadConnections > 32 || u.UploadMaxThreads < 1 || u.UploadMaxThreads > 32 {
		return errors.New("กำหนดเธรดและการเชื่อมต่ออัปโหลดระหว่าง 1 ถึง 32")
	}
	if u.UploadParallelParts < 1 || u.UploadParallelParts > 8 {
		return errors.New("กำหนดส่วนที่อัปโหลดพร้อมกันระหว่าง 1 ถึง 8")
	}
	return nil
}

// Plan shares a connection pool across the documents of one upload.
func (u UploadSettings) Plan(count int) (parallel, threads int) {
	u = u.Effective()
	limit := min(u.UploadMaxThreads, u.UploadConnections)
	parallel = max(1, min(count, u.UploadParallelParts, limit))
	return parallel, max(1, min(u.UploadThreads, limit/parallel))
}
