// Package storagetest provides an in-memory storage.Store for tests of the
// packages that use storage.
package storagetest

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"

	"github.com/tosinshada/pg-lifeboat/internal/storage"
)

// Memory is an in-memory Store. It records every call, holds uploads
// invisible until completed, and lets tests inject failures.
type Memory struct {
	mu      sync.Mutex
	objects map[string][]byte
	calls   []string
	pending int

	// FailPut, FailComplete and FailGet, when set, return an error for a
	// key to make that call fail.
	FailPut      func(key string) error
	FailComplete func(key string) error
	FailGet      func(key string) error
	// FailList makes ListPrefixes fail.
	FailList error
	// OnWrite is called before each write to an upload.
	OnWrite func(ctx context.Context, key string) error
}

// NewMemory returns an empty store.
func NewMemory() *Memory {
	return &Memory{objects: map[string][]byte{}}
}

func (m *Memory) record(format string, args ...any) {
	m.calls = append(m.calls, fmt.Sprintf(format, args...))
}

// Bucket implements storage.Store.
func (m *Memory) Bucket() string { return "memory" }

// Calls returns the calls made, in order, as "op key".
func (m *Memory) Calls() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.calls...)
}

// Pending returns the number of uploads neither completed nor aborted.
func (m *Memory) Pending() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.pending
}

// Keys returns the stored keys, sorted.
func (m *Memory) Keys() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	keys := make([]string, 0, len(m.objects))
	for k := range m.objects {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// Object returns a stored object's bytes.
func (m *Memory) Object(key string) ([]byte, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.objects[key]
	return b, ok
}

// SetObject stores an object directly, without recording a call.
func (m *Memory) SetObject(key string, data []byte) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.objects[key] = append([]byte(nil), data...)
}

// Put implements storage.Store.
func (m *Memory) Put(ctx context.Context, key string, data []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.record("put %s", key)
	if m.FailPut != nil {
		if err := m.FailPut(key); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	m.objects[key] = append([]byte(nil), data...)
	return nil
}

// Get implements storage.Store.
func (m *Memory) Get(_ context.Context, key string) (*storage.Object, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.record("get %s", key)
	if m.FailGet != nil {
		if err := m.FailGet(key); err != nil {
			return nil, err
		}
	}
	b, ok := m.objects[key]
	if !ok {
		return nil, fmt.Errorf("reading memory/%s: %w", key, storage.ErrNotFound)
	}
	return &storage.Object{Body: io.NopCloser(bytes.NewReader(b)), Size: int64(len(b))}, nil
}

// ListPrefixes implements storage.Store.
func (m *Memory) ListPrefixes(_ context.Context, prefix string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.record("list %s", prefix)
	if m.FailList != nil {
		return nil, m.FailList
	}
	seen := map[string]bool{}
	var out []string
	for k := range m.objects {
		rest, ok := strings.CutPrefix(k, prefix)
		if !ok {
			continue
		}
		dir, _, isDir := strings.Cut(rest, "/")
		if isDir && !seen[dir] {
			seen[dir] = true
			out = append(out, dir)
		}
	}
	sort.Strings(out)
	return out, nil
}

// Create implements storage.Store.
func (m *Memory) Create(ctx context.Context, key string) storage.Upload {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.record("create %s", key)
	m.pending++
	return &memUpload{m: m, key: key, ctx: ctx}
}

type memUpload struct {
	m    *Memory
	key  string
	ctx  context.Context
	buf  bytes.Buffer
	done bool
}

func (u *memUpload) Write(p []byte) (int, error) {
	if u.done {
		return 0, fmt.Errorf("upload to %s already finished", u.key)
	}
	if u.m.OnWrite != nil {
		if err := u.m.OnWrite(u.ctx, u.key); err != nil {
			return 0, err
		}
	}
	if err := u.ctx.Err(); err != nil {
		return 0, err
	}
	return u.buf.Write(p)
}

func (u *memUpload) finish(op string) {
	u.m.mu.Lock()
	defer u.m.mu.Unlock()
	u.done = true
	u.m.pending--
	u.m.record("%s %s", op, u.key)
}

func (u *memUpload) Complete(ctx context.Context) error {
	if u.done {
		return fmt.Errorf("upload to %s already finished", u.key)
	}
	if u.m.FailComplete != nil {
		if err := u.m.FailComplete(u.key); err != nil {
			_ = u.Abort()
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		_ = u.Abort()
		return err
	}
	u.finish("complete")
	u.m.mu.Lock()
	u.m.objects[u.key] = append([]byte(nil), u.buf.Bytes()...)
	u.m.mu.Unlock()
	return nil
}

func (u *memUpload) Abort() error {
	if u.done {
		return nil
	}
	u.finish("abort")
	return nil
}
