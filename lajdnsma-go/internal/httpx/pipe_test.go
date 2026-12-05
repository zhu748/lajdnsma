package httpx

import (
	"context"
	"errors"
	"io"
	"sync/atomic"
	"testing"
	"time"
)

func TestPipeStreamCancellationUnblocksWriter(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	started := make(chan struct{})
	done := make(chan error, 1)
	var released atomic.Int32
	stream := PipeStream(ctx, func(_ context.Context, w io.Writer) error {
		close(started)
		_, err := io.WriteString(w, "unread chunk")
		done <- err
		return err
	}, func() { released.Add(1) })
	t.Cleanup(func() { _ = stream.Close() })

	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("producer did not start")
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("write succeeded without a downstream reader")
		}
	case <-time.After(time.Second):
		t.Fatal("cancellation did not unblock the pipe writer")
	}
	if _, err := stream.Read(make([]byte, 1)); !errors.Is(err, context.Canceled) {
		t.Fatalf("read returned %v, want context cancellation", err)
	}
	_ = stream.Close()
	if released.Load() != 1 {
		t.Fatalf("released %d times", released.Load())
	}
}
