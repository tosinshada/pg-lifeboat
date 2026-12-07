package restore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/tosinshada/pg-lifeboat/internal/pgtool"
	"github.com/tosinshada/pg-lifeboat/internal/storage"
	"github.com/tosinshada/pg-lifeboat/internal/stream"
)

// RunFunc runs a client tool; pgtool.Run in production.
type RunFunc func(ctx context.Context, c pgtool.Command) error

// Expected is the size and digest the manifest records for an object.
type Expected struct {
	Bytes  int64
	SHA256 string
}

// ChecksumError reports a stored object that does not match the manifest.
type ChecksumError struct {
	Location    string
	Want        Expected
	GotBytes    int64
	GotSHA256   string
	DecodeError error
	ToolError   error
	// Unused is set when the object was checked before any of it was used.
	Unused bool
}

func (e *ChecksumError) Error() string {
	consequence := "the dump was altered or corrupted after backup, and whatever was restored from it must not be trusted"
	if e.Unused {
		consequence = "the object was altered or corrupted after backup; nothing was applied from it"
	}
	return fmt.Sprintf("checksum mismatch: %s does not match the manifest (stored %d bytes, sha256 %s; expected %d bytes, sha256 %s); %s",
		e.Location, e.GotBytes, e.GotSHA256, e.Want.Bytes, e.Want.SHA256, consequence)
}

// guardedReader serialises reads and can be closed, so that once the tool
// has returned nothing else reads the source, even a copy goroutine the
// exec package gave up waiting for.
type guardedReader struct {
	mu     sync.Mutex
	r      io.Reader
	closed bool
	err    error
}

var errSourceClosed = errors.New("source closed")

func (g *guardedReader) Read(p []byte) (int, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return 0, errSourceClosed
	}
	n, err := g.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) && g.err == nil {
		g.err = err
	}
	return n, err
}

func (g *guardedReader) close() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.closed = true
	return g.err
}

// feedObject streams the object at key through hashing, the stage and
// decompression into cmd's standard input and runs cmd. The stored bytes are
// then checked against want; a mismatch is a *ChecksumError, reported in
// preference to the tool's own error, which it explains. Nothing is written
// to local disk.
func feedObject(ctx context.Context, store storage.Store, run RunFunc, key string, want Expected, stage stream.Stage, cmd pgtool.Command) error {
	location := "s3://" + store.Bucket() + "/" + key
	obj, err := store.Get(ctx, key)
	if err != nil {
		return err
	}
	defer func() { _ = obj.Body.Close() }()
	r, err := stream.NewReader(obj.Body, stage)
	if err != nil {
		return err
	}
	defer r.Close()

	src := &guardedReader{r: r}
	cmd.Stdin = src
	runErr := run(ctx, cmd)
	decodeErr := src.close()
	if ctx.Err() != nil {
		return fmt.Errorf("%w: %w", pgtool.ErrInterrupted, ctx.Err())
	}
	// A tool failure with clean input needs no verification: the data is
	// not suspect, and draining a large object would only cost time.
	if runErr != nil && decodeErr == nil {
		return runErr
	}
	if err := r.Drain(); err != nil {
		return fmt.Errorf("reading %s: %w", location, err)
	}
	d := r.Digest()
	if d.Bytes() != want.Bytes || d.SHA256() != want.SHA256 {
		return &ChecksumError{Location: location, Want: want, GotBytes: d.Bytes(), GotSHA256: d.SHA256(), DecodeError: decodeErr, ToolError: runErr}
	}
	if decodeErr != nil {
		return fmt.Errorf("decompressing %s: %w", location, decodeErr)
	}
	return runErr
}
