// Package storage keeps backup sets in an S3-compatible bucket: the key
// layout, a streaming multipart uploader with bounded memory, reads, and
// finding the sets of a server.
package storage

import (
	"context"
	"errors"
	"io"
)

// Store is what the backup, restore and list code needs from a bucket.
// Keys are full object keys.
type Store interface {
	// Bucket names the bucket, for messages.
	Bucket() string
	// Create starts an upload to key. Data written to it is buffered and
	// sent in parts; nothing is visible at key until Complete succeeds.
	Create(ctx context.Context, key string) Upload
	// Put stores a small object in one request.
	Put(ctx context.Context, key string, data []byte) error
	// Get opens an object for reading. A missing object gives an error
	// wrapping ErrNotFound.
	Get(ctx context.Context, key string) (*Object, error)
	// ListPrefixes returns the names of the "directories" directly below
	// prefix (which ends in '/'), without the prefix or trailing '/'.
	ListPrefixes(ctx context.Context, prefix string) ([]string, error)
	// ListKeys returns every object key under prefix, sorted.
	ListKeys(ctx context.Context, prefix string) ([]string, error)
	// Delete removes the keys. Keys that do not exist are not an error. When
	// some keys cannot be removed it returns a *DeleteError naming them,
	// after trying every key.
	Delete(ctx context.Context, keys []string) error
}

// Upload is an object being written. Callers write the data, then call
// Complete when, and only when, the data is known to be whole; on any
// failure they call Abort. Abort after Complete, or twice, does nothing.
type Upload interface {
	io.Writer
	Complete(ctx context.Context) error
	Abort() error
}

// Object is an object opened for reading.
type Object struct {
	Body io.ReadCloser
	// Size is the object's size in bytes.
	Size int64
}

// ErrNotFound is wrapped by errors for objects that do not exist.
var ErrNotFound = errors.New("object not found")
