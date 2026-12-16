package backup

import (
	"context"
	"errors"
	"slices"
	"time"
)

// Receipt carries the optional document DC already included in a send response.
type Receipt struct {
	MessageID int64
	DCID      int
}

type DocumentRef struct {
	ID  int64
	Key string
}

type DCInfo struct {
	Current   int    `json:"current"`
	Nearest   int    `json:"nearest"`
	Country   string `json:"country"`
	ElapsedMS int64  `json:"elapsedMs"`
	CheckedAt string `json:"checkedAt"`
}

// DCProvider is optional. An offline store has no Telegram endpoint.
type DCProvider interface {
	CurrentDC() int
	InspectDC(context.Context) (DCInfo, error)
	LookupDC(context.Context, string, []DocumentRef) ([]int, error)
}

var ErrNoDC = errors.New("DC information requires Telegram mode")

// UploadTarget describes the requested connection, never a storage receipt.
type UploadTarget struct {
	DC        int  `json:"uploadDC"`
	MediaOnly bool `json:"uploadMediaOnly,omitempty"`
}

func (target UploadTarget) Valid() bool {
	return target.DC >= 0 && target.DC <= 5 && (!target.MediaOnly || target.DC == 4)
}

type uploadDCProvider interface {
	BeginUploadDC(context.Context, UploadTarget) (context.Context, func(), error)
}

func (s *Service) ValidUploadDC(target UploadTarget) bool {
	_, supported := s.store.(uploadDCProvider)
	return target.Valid() && (target.DC == 0 || supported)
}

func (s *Service) CurrentDC() int {
	if provider, ok := s.store.(DCProvider); ok {
		return provider.CurrentDC()
	}
	return 0
}

func (s *Service) InspectDC(ctx context.Context) (DCInfo, error) {
	provider, ok := s.store.(DCProvider)
	if !ok {
		return DCInfo{}, ErrNoDC
	}
	return provider.InspectDC(ctx)
}

// CheckFileDC reads document metadata only. Never rewrite the remote manifest.
// Read locks allow an active stream to continue and exclude concurrent deletion.
func (s *Service) CheckFileDC(ctx context.Context, id string) (File, error) {
	provider, ok := s.store.(DCProvider)
	if !ok {
		return File{}, ErrNoDC
	}
	if !s.dcCheck.TryLock() {
		return File{}, ErrBusy
	}
	defer s.dcCheck.Unlock()
	f, err := s.openRead(id)
	if err != nil {
		return File{}, err
	}
	defer s.endRead(id)
	refs := make([]DocumentRef, len(f.Parts))
	for i, p := range f.Parts {
		refs[i] = DocumentRef{ID: p.MessageID, Key: partKey(id, i+1)}
	}
	values, err := provider.LookupDC(ctx, f.Channel, refs)
	if err != nil {
		return File{}, err
	}
	if len(values) != len(refs) {
		return File{}, ErrIntegrity
	}
	if err := ctx.Err(); err != nil {
		return File{}, err
	}
	f.Parts = slices.Clone(f.Parts)
	for i, v := range values {
		f.Parts[i].DCID = max(v, 0)
	}
	f.DCCheckedAt = time.Now().UTC().Format(time.RFC3339)
	if err := s.save(f); err != nil {
		return File{}, err
	}
	return f, nil
}
