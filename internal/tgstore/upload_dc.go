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
	id, home      int
	mediaOnly     bool
	rpc           *tg.Client // file parts only
	documents     *tg.Client
	openDocuments func(context.Context) (*tg.Client, error)
}

// UploadDCError exposes only a stage and Telegram's symbolic error to the dashboard.
type UploadDCError struct {
	dc        int
	mediaOnly bool
	stage     string
	err       error
}

var rpcCode = regexp.MustCompile("^[A-Z][A-Z0-9_]{0,79}$")

func (e *UploadDCError) Error() string {
	msg := fmt.Sprintf("DC%d · %sไม่สำเร็จ", e.dc, e.stage)
	if e.mediaOnly {
		if errors.Is(e.err, telegram.ErrNoMediaOnly) {
			return "Media-only DC4 · Telegram ไม่ได้แจ้งปลายทาง Media-only สำหรับบัญชีนี้ ลองเลือก Auto ในตั้งค่า Worker"
		}
		msg = "Media-only " + msg
	}
	if rpc, ok := tgerr.As(e.err); ok && rpcCode.MatchString(rpc.Message) {
		msg += " (" + rpc.Message + ")"
		if rpc.Type == "USER_MIGRATE" && rpc.Argument > 0 {
			msg += fmt.Sprintf(" · Telegram ให้บัญชีนี้ส่งผ่าน DC%d ลองเลือก Auto หรือใช้บัญชีที่เชื่อมต่อ DC%d", rpc.Argument, e.dc)
		}
	}
	return msg
}
func (e *UploadDCError) Unwrap() error { return e.err }

func (t *dcUpload) failure(stage string, err error) error {
	if t == nil {
		return err
	}
	return &UploadDCError{dc: t.id, mediaOnly: t.mediaOnly, stage: stage, err: err}
}

func (s *Store) BeginUploadDC(ctx context.Context, target backup.UploadTarget) (context.Context, func(), error) {
	return openUploadDC(ctx, target, s.CurrentDC(), s.watch, s.client.DC, s.client.MediaOnly, s.uploadConnections)
}

type openPool func(context.Context, int, int64) (telegram.CloseInvoker, error)

// Keep the account's primary connection untouched. Unlike FileDC, this pool
// cannot transparently follow FILE_MIGRATE to a different upload target.
func openUploadDC(ctx context.Context, dest backup.UploadTarget, home int, watch telegram.Middleware, regular, media openPool, sizes ...int64) (context.Context, func(), error) {
	if !dest.Valid() || dest.DC == 0 {
		return ctx, nil, backup.ErrInvalid
	}
	target := &dcUpload{id: dest.DC, home: home, mediaOnly: dest.MediaOnly}
	open := regular
	if dest.MediaOnly {
		open = media
	}
	size := int64(3)
	if len(sizes) > 0 && sizes[0] > 0 {
		size = sizes[0]
	}
	pool, err := open(ctx, dest.DC, size)
	if err != nil {
		return ctx, nil, target.failure("เชื่อมต่อ", err)
	}
	client := func(inv tg.Invoker) *tg.Client {
		if watch != nil {
			inv = watch.Handle(inv)
		}
		return tg.NewClient(inv)
	}
	target.rpc = client(pool)
	target.documents = target.rpc
	var metadata telegram.CloseInvoker
	if dest.MediaOnly && dest.DC != home {
		// messages.uploadMedia is a regular RPC, not a media transfer. Only
		// open this pool after DC4 accepted the bytes. Publishing is serialized.
		target.documents = nil
		target.openDocuments = func(ctx context.Context) (*tg.Client, error) {
			conn, err := regular(ctx, dest.DC, 1)
			if err != nil {
				return nil, err
			}
			metadata = conn
			return client(conn), nil
		}
	}
	return context.WithValue(ctx, uploadKey{}, target), func() {
		if metadata != nil {
			_ = metadata.Close()
		}
		_ = pool.Close()
	}, nil
}

// The temporary InputFile has no DC field. Resolve it where its bytes were
// uploaded, then let the primary connection post the reference to the channel.
func (t *dcUpload) prepare(ctx context.Context, ch *tg.Channel, media tg.InputMediaClass) (tg.InputMediaClass, error) {
	if t == nil || t.id == t.home {
		return media, nil
	}
	if t.documents == nil {
		rpc, err := t.openDocuments(ctx)
		if err != nil {
			return nil, t.failure("เชื่อมต่อเพื่อสร้างเอกสาร", err)
		}
		t.documents = rpc
	}
	result, err := t.documents.MessagesUploadMedia(ctx, &tg.MessagesUploadMediaRequest{Peer: ch.AsInputPeer(), Media: media})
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
