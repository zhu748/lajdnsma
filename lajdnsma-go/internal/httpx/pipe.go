package httpx

import (
	"context"
	"io"
	"sync"
)

// PipeStream runs a response producer until it finishes or the request is
// cancelled. Closing the pipe wakes readers and writers blocked on each other.
func PipeStream(ctx context.Context, produce func(context.Context, io.Writer) error, release func()) io.ReadCloser {
	streamCtx, cancel := context.WithCancel(ctx)
	reader, writer := io.Pipe()
	cleanup := func() {}
	if release != nil {
		cleanup = sync.OnceFunc(release)
	}
	stop := context.AfterFunc(streamCtx, func() {
		_ = writer.CloseWithError(context.Cause(streamCtx))
		cleanup()
	})
	go func() {
		defer cancel()
		defer stop()
		defer cleanup()
		defer writer.Close()
		err := streamCtx.Err()
		if err == nil {
			err = produce(streamCtx, writer)
		}
		_ = writer.CloseWithError(err)
	}()
	return &pipeStream{PipeReader: reader, cancel: cancel, cleanup: cleanup}
}

type pipeStream struct {
	*io.PipeReader
	cancel  context.CancelFunc
	cleanup func()
}

func (s *pipeStream) Close() error {
	err := s.PipeReader.Close()
	s.cancel()
	s.cleanup()
	return err
}
