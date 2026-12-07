package backup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/tosinshada/pg-lifeboat/internal/pgtool"
	"github.com/tosinshada/pg-lifeboat/internal/storage"
	"github.com/tosinshada/pg-lifeboat/internal/stream"
)

// RunFunc runs a client tool; pgtool.Run in production, a fake in tests.
type RunFunc func(ctx context.Context, c pgtool.Command) error

// Stored describes an object that was stored.
type Stored struct {
	Bytes    int64
	SHA256   string
	Duration time.Duration
}

// stickyWriter remembers the first write error, so that a storage failure
// is reported as itself rather than as the tool's broken pipe.
type stickyWriter struct {
	mu  sync.Mutex
	w   io.Writer
	err error
}

func (s *stickyWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return 0, s.err
	}
	n, err := s.w.Write(p)
	if err != nil {
		s.err = err
	}
	return n, err
}

func (s *stickyWriter) failure() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

// dumpObject runs a client tool whose standard output is the object, and
// streams that output through compression, the stage and hashing into an
// upload to key. The upload is completed only when the tool exited 0, the
// encoder closed cleanly and every part was sent; on any failure it is
// aborted, so a truncated dump never becomes an object.
func dumpObject(ctx context.Context, store storage.Store, run RunFunc, key string, level int, stage stream.Stage, cmd pgtool.Command) (Stored, error) {
	start := time.Now()
	up := store.Create(ctx, key)
	abort := func(cause error) (Stored, error) {
		if err := up.Abort(); err != nil {
			cause = fmt.Errorf("%w (and aborting the upload failed: %v)", cause, err)
		}
		return Stored{}, cause
	}

	sink := &stickyWriter{w: up}
	w, err := stream.NewWriter(sink, level, stage)
	if err != nil {
		return abort(err)
	}
	cmd.Stdout = w
	runErr := run(ctx, cmd)
	// A storage failure explains a tool failure (a broken pipe), so it is
	// reported first.
	if err := sink.failure(); err != nil {
		return abort(err)
	}
	if runErr != nil {
		return abort(runErr)
	}
	if err := w.Close(); err != nil {
		return abort(err)
	}
	if err := sink.failure(); err != nil {
		return abort(err)
	}
	if err := ctx.Err(); err != nil {
		return abort(fmt.Errorf("%w: %w", pgtool.ErrInterrupted, err))
	}
	if err := up.Complete(ctx); err != nil {
		return Stored{}, err
	}
	d := w.Digest()
	return Stored{Bytes: d.Bytes(), SHA256: d.SHA256(), Duration: time.Since(start)}, nil
}

// interrupted reports whether err comes from cancellation.
func interrupted(err error) bool {
	return errors.Is(err, pgtool.ErrInterrupted) || errors.Is(err, context.Canceled)
}
