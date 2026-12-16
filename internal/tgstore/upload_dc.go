package tgstore

import (
	"context"
	"errors"
	"fmt"
	"regexp"

	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"worker-telegram-backup/internal/backup"
)

type uploadKey struct{}
type dcUpload struct {
	id, home int
	rpc      *tg.Client
}

// UploadDCError exposes only a stage and Telegram's symbolic error to the dashboard.
type UploadDCError struct {
	dc    int
	stage string
	err   error
}

var rpcCode = regexp.MustCompile("^[A-Z][A-Z0-9_]{0,79}$")

func (e *UploadDCError) Error() string {
	msg := fmt.Sprintf("DC%d · %sไม่สำเร็จ", e.dc, e.stage)
	if rpc, ok := tgerr.As(e.err); ok && rpcCode.MatchString(rpc.Message) {
		msg += " (" + rpc.Message + ")"
	}
	return msg
}
func (e *UploadDCError) Unwrap() error { return e.err }

func (t *dcUpload) failure(stage string, err error) error {
	if t == nil {
		return err
	}
	return &UploadDCError{dc: t.id, stage: stage, err: err}
}

func (s *Store) BeginUploadDC(ctx context.Context, dc int) (context.Context, func(), error) {
	return openUploadDC(ctx, dc, s.CurrentDC(), s.watch, s.client.DC)
}

// Keep the account's primary connection untouched. Unlike FileDC, this pool
// cannot transparently follow FILE_MIGRATE to a different upload target.
func openUploadDC(ctx context.Context, dc, home int, watch telegram.Middleware, open func(context.Context, int, int64) (telegram.CloseInvoker, error)) (context.Context, func(), error) {
	if dc < 1 || dc > 5 {
		return ctx, nil, backup.ErrInvalid
	}
	target := &dcUpload{id: dc, home: home}
	pool, err := open(ctx, dc, 3)
	if err != nil {
		return ctx, nil, target.failure("เชื่อมต่อ", err)
	}
	var inv tg.Invoker = pool
	if watch != nil {
		inv = watch.Handle(inv)
	}
	target.rpc = tg.NewClient(inv)
	return context.WithValue(ctx, uploadKey{}, target), func() { _ = pool.Close() }, nil
}

// The temporary InputFile has no DC field. Resolve it where its bytes were
// uploaded, then let the primary connection post the reference to the channel.
func (t *dcUpload) prepare(ctx context.Context, ch *tg.Channel, media tg.InputMediaClass) (tg.InputMediaClass, error) {
	if t == nil || t.id == t.home {
		return media, nil
	}
	result, err := t.rpc.MessagesUploadMedia(ctx, &tg.MessagesUploadMediaRequest{Peer: ch.AsInputPeer(), Media: media})
	if err != nil {
		return nil, t.failure("สร้างเอกสารที่ DC ปลายทาง", err)
	}
	if m, ok := result.(*tg.MessageMediaDocument); ok && m != nil {
		if doc, ok := m.Document.(*tg.Document); ok && doc != nil && doc.ID != 0 {
			return &tg.InputMediaDocument{ID: doc.AsInput()}, nil
		}
	}
	return nil, t.failure("ยืนยันเอกสาร", errors.New("missing Telegram document"))
}
