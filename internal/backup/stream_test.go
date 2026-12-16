package backup

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

type waitingWriter struct {
	started chan struct{}
	ctx     context.Context
}

func (w waitingWriter) Write(p []byte) (int, error) {
	close(w.started)
	<-w.ctx.Done()
	return 0, w.ctx.Err()
}

func TestSeekWhileStreaming(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	s, err := Open(root+"/index", Local{Root: root + "/objects"}, 4)
	if err != nil {
		t.Fatal(err)
	}
	f, err := s.Upload(ctx, "source", "clip.mp4", 10, strings.NewReader("0123456789"))
	if err != nil {
		t.Fatal(err)
	}
	readCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	started := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- s.Stream(readCtx, f.ID, 0, 10, waitingWriter{started, readCtx})
	}()
	select {
	case <-started:
	case err := <-done:
		t.Fatal("playback ended too early", err)
	}
	if err = s.Delete(ctx, f.ID); !errors.Is(err, ErrBusy) {
		t.Fatal("delete during stream", err)
	}
	var out bytes.Buffer
	if err = s.Stream(ctx, f.ID, 7, 3, &out); err != nil || out.String() != "789" {
		t.Fatal("overlapping seek", err, out.String())
	}
	if err = s.Restore(ctx, f.ID, 0, io.Discard); err != nil {
		t.Fatal("verified restore during playback", err)
	}
	cancel()
	if err = <-done; !errors.Is(err, context.Canceled) {
		t.Fatal("cancellation", err)
	}
	if err = s.Delete(ctx, f.ID); err != nil {
		t.Fatal("reader not released", err)
	}
}
