package tgstore

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"worker-telegram-backup/internal/backup"
)

func TestMediaOnlyDC4(t *testing.T) {
	for _, scenario := range []string{"no endpoint", "migrate", "accepted", "same home"} {
		t.Run(scenario, func(t *testing.T) {
			home := 5
			if scenario == "same home" {
				home = 4
			}
			var openedMedia, openedRPC, posted, chunks, prepared int
			media := &testDCPool{InvokeFunc: func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
				if _, ok := in.(*tg.UploadSaveFilePartRequest); !ok {
					return errors.New("non-file request on media-only connection")
				}
				chunks++
				if scenario == "migrate" {
					return tgerr.New(303, "USER_MIGRATE_5")
				}
				out.(*tg.BoolBox).Bool = &tg.BoolTrue{}
				return nil
			}}
			regular := &testDCPool{InvokeFunc: func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
				if _, ok := in.(*tg.MessagesUploadMediaRequest); !ok {
					return errors.New("file bytes on regular DC connection")
				}
				prepared++
				out.(*tg.MessageMediaBox).MessageMedia = &tg.MessageMediaDocument{Document: &tg.Document{ID: 88, DCID: 4, AccessHash: 99, Size: 6, FileReference: []byte("ref")}}
				return nil
			}}
			openRPC := func(_ context.Context, dc int, n int64) (telegram.CloseInvoker, error) {
				openedRPC++
				if dc != 4 || n != 1 {
					t.Fatal(dc, n)
				}
				return regular, nil
			}
			openMedia := func(_ context.Context, dc int, n int64) (telegram.CloseInvoker, error) {
				openedMedia++
				if dc != 4 || n != 3 {
					t.Fatal(dc, n)
				}
				if scenario == "no endpoint" {
					return nil, telegram.ErrNoMediaOnly
				}
				return media, nil
			}
			ctx, release, err := openUploadDC(t.Context(), backup.UploadTarget{DC: 4, MediaOnly: true}, home, nil, openRPC, openMedia)
			if openedMedia != 1 {
				t.Fatal(openedMedia)
			}
			if scenario == "no endpoint" {
				if !errors.Is(err, telegram.ErrNoMediaOnly) || !strings.Contains(err.Error(), "Media-only") || openedRPC != 0 || release != nil {
					t.Fatal(err, openedRPC)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			api := tg.NewClient(telegram.InvokeFunc(func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
				req, ok := in.(*tg.MessagesSendMediaRequest)
				if !ok {
					return errors.New("unexpected home request")
				}
				if home != 4 {
					if _, ok := req.Media.(*tg.InputMediaDocument); !ok {
						return errors.New("missing prepared reference")
					}
				}
				posted++
				out.(*tg.UpdatesBox).Updates = &tg.UpdateShortSentMessage{ID: 42, Media: dcMessage(42, 5, "key").Media}
				return nil
			}))
			send := func() (backup.Receipt, error) {
				return putDocument(ctx, api, &tg.Channel{ID: 12}, "key", "file.mp4", 6, strings.NewReader("123456"), nil)
			}
			got, err := send()
			if scenario == "migrate" {
				release()
				if err == nil || !strings.Contains(err.Error(), "USER_MIGRATE_5") || !strings.Contains(err.Error(), "Media-only") || openedRPC != 0 || posted != 0 || !media.closed {
					t.Fatal(err, openedRPC, posted)
				}
				return
			}
			if err != nil || got.DCID != 5 {
				t.Fatal(got, err)
			}
			_, err = send()
			release()
			if err != nil || openedMedia != 1 || chunks != 2 || posted != 2 || !media.closed {
				t.Fatal(err, chunks, posted)
			}
			if home == 4 && openedRPC != 0 || home != 4 && (openedRPC != 1 || prepared != 2 || !regular.closed) {
				t.Fatal(openedRPC, prepared, regular.closed)
			}
		})
	}
}
