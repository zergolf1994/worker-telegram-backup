package tgstore

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"worker-telegram-backup/internal/backup"
)

type testDCPool struct {
	telegram.InvokeFunc
	closed bool
}

func (p *testDCPool) Close() error { p.closed = true; return nil }

func TestExplicitUploadDC(t *testing.T) {
	for _, tc := range []struct {
		name           string
		target, stored int
		reject         string
		missing        bool
	}{
		{"requested", 4, 4, "", false},
		{"stored elsewhere", 4, 5, "", false},
		{"recheck", 4, 2, "", true},
		{"unknown", 4, 0, "", true},
		{"reject part", 4, 0, "FILE_MIGRATE_5", false},
		{"reject document", 4, 0, "USER_MIGRATE_5", false},
		{"home", 5, 5, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var parts, prepared, submitted, read atomic.Int32
			pool := &testDCPool{}
			pool.InvokeFunc = func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
				switch in.(type) {
				case *tg.UploadSaveFilePartRequest, *tg.UploadSaveBigFilePartRequest:
					parts.Add(1)
					if tc.reject == "FILE_MIGRATE_5" {
						return tgerr.New(303, "FILE_MIGRATE_5")
					}
					out.(*tg.BoolBox).Bool = &tg.BoolTrue{}
				case *tg.MessagesUploadMediaRequest:
					prepared.Add(1)
					if tc.reject == "USER_MIGRATE_5" {
						return tgerr.New(303, tc.reject)
					}
					out.(*tg.MessageMediaBox).MessageMedia = &tg.MessageMediaDocument{Document: &tg.Document{ID: 61, AccessHash: 191, DCID: tc.target, Size: 6, FileReference: []byte("ref")}}
				default:
					t.Errorf("unexpected target call %T", in)
					return errors.New("bad request")
				}
				return nil
			}
			api := tg.NewClient(telegram.InvokeFunc(func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
				switch v := in.(type) {
				case *tg.MessagesSendMediaRequest:
					submitted.Add(1)
					if tc.target == 5 {
						if _, ok := v.Media.(*tg.InputMediaUploadedDocument); !ok {
							t.Fatal("expected direct send")
						}
					} else {
						if doc, ok := v.Media.(*tg.InputMediaDocument); !ok || doc.ID.(*tg.InputDocument).ID != 61 {
							t.Fatal("wrong document")
						}
					}
					dc := tc.stored
					if tc.missing {
						dc = 0
					}
					out.(*tg.UpdatesBox).Updates = &tg.UpdateShortSentMessage{ID: 42, Media: dcMessage(42, dc, "x").Media}
				case *tg.ChannelsGetMessagesRequest:
					read.Add(1)
					if tc.stored == 0 {
						return errors.New("metadata temporarily unavailable")
					}
					out.(*tg.MessagesMessagesBox).Messages = &tg.MessagesMessages{Messages: []tg.MessageClass{dcMessage(42, tc.stored, "key")}}
				default:
					t.Fatalf("unexpected primary call %T", in)
				}
				return nil
			}))
			conn, close, err := openUploadDC(t.Context(), backup.UploadTarget{DC: tc.target}, 5, nil, func(_ context.Context, id int, n int64) (telegram.CloseInvoker, error) {
				if id != tc.target || n < 1 {
					t.Fatal(id, n)
				}
				return pool, nil
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			result, err := putDocument(conn, api, &tg.Channel{ID: 12}, "key", "x.mp4", 6, strings.NewReader("123456"), nil)
			close()
			if !pool.closed || parts.Load() != 1 {
				t.Fatal(pool.closed, parts.Load())
			}
			if tc.reject != "" {
				var failure *UploadDCError
				if !errors.As(err, &failure) || !strings.Contains(failure.Error(), tc.reject) || submitted.Load() > 0 {
					t.Fatal("unexpected fallback", err)
				}
				return
			}
			if err != nil || result.MessageID != 42 || result.DCID != tc.stored || submitted.Load() != 1 || (prepared.Load() == 1) != (tc.target != 5) || (read.Load() == 1) != tc.missing {
				t.Fatal(result, err, prepared.Load(), read.Load())
			}
		})
	}
}

func TestUploadDCConnectionError(t *testing.T) {
	underlying := errors.New("sensitive connection details")
	_, release, err := openUploadDC(t.Context(), backup.UploadTarget{DC: 4}, 5, nil, func(context.Context, int, int64) (telegram.CloseInvoker, error) {
		return nil, underlying
	}, nil)
	if release != nil || !errors.Is(err, underlying) || !strings.Contains(err.Error(), "DC4") || strings.Contains(err.Error(), "sensitive") {
		t.Fatal(err)
	}
}

func TestUploadDCMigrateHint(t *testing.T) {
	err := (&dcUpload{id: 4}).failure("อัปโหลดข้อมูล", tgerr.New(303, "USER_MIGRATE_5"))
	for _, s := range []string{"DC4", "USER_MIGRATE_5", "DC5", "Auto"} {
		if !strings.Contains(err.Error(), s) {
			t.Fatalf("missing %q in %v", s, err)
		}
	}
}

func TestLargeUploadDC(t *testing.T) {
	const size = 12 << 20
	var bytesSent atomic.Int64
	pool := &testDCPool{InvokeFunc: func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
		switch v := in.(type) {
		case *tg.UploadSaveBigFilePartRequest:
			bytesSent.Add(int64(len(v.Bytes)))
			out.(*tg.BoolBox).Bool = &tg.BoolTrue{}
		case *tg.MessagesUploadMediaRequest:
			if bytesSent.Load() != size {
				return errors.New("incomplete upload")
			}
			out.(*tg.MessageMediaBox).MessageMedia = &tg.MessageMediaDocument{Document: &tg.Document{ID: 61, DCID: 4, Size: size}}
		default:
			return errors.New("unexpected target request")
		}
		return nil
	}}
	ctx, release, err := openUploadDC(t.Context(), backup.UploadTarget{DC: 4}, 5, nil, func(context.Context, int, int64) (telegram.CloseInvoker, error) { return pool, nil }, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	api := tg.NewClient(telegram.InvokeFunc(func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
		if _, ok := in.(*tg.MessagesSendMediaRequest); !ok {
			return errors.New("unexpected home request")
		}
		out.(*tg.UpdatesBox).Updates = &tg.UpdateShortSentMessage{ID: 42, Media: dcMessage(42, 4, "x").Media}
		return nil
	}))
	result, err := putDocument(ctx, api, &tg.Channel{ID: 12}, "key", "video.mp4", size, strings.NewReader(strings.Repeat("v", size)), nil)
	if err != nil || result.DCID != 4 || bytesSent.Load() != size {
		t.Fatal(result, err, bytesSent.Load())
	}
}
