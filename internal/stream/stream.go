// Package stream builds the byte pipelines between the client tools and
// storage: zstd compression, a stage seam for encryption, and a SHA-256 and
// byte count taken over the stored bytes.
package stream

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash"
	"io"

	"github.com/klauspost/compress/zstd"
)

// Stage transforms the stored bytes: on backup it wraps the writer that
// leads to storage, on restore the reader that comes from it. Encryption
// arrives later as a Stage; Identity is the only one now.
type Stage interface {
	WrapWriter(w io.Writer) (io.WriteCloser, error)
	WrapReader(r io.Reader) (io.Reader, error)
}

// Identity passes bytes through unchanged.
type Identity struct{}

// WrapWriter implements Stage.
func (Identity) WrapWriter(w io.Writer) (io.WriteCloser, error) { return nopWriteCloser{w}, nil }

// WrapReader implements Stage.
func (Identity) WrapReader(r io.Reader) (io.Reader, error) { return r, nil }

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }

// EncoderLevel maps a zstd level (1 to 19) onto the encoder's speed tiers.
func EncoderLevel(level int) zstd.EncoderLevel {
	return zstd.EncoderLevelFromZstd(level)
}

// NewEncoder returns a zstd encoder writing to w at the given level. Close
// it to flush the final frame.
func NewEncoder(w io.Writer, level int) (*zstd.Encoder, error) {
	enc, err := zstd.NewWriter(w, zstd.WithEncoderLevel(EncoderLevel(level)))
	if err != nil {
		return nil, fmt.Errorf("starting zstd encoder: %w", err)
	}
	return enc, nil
}

// NewDecoder returns a zstd decoder reading from r.
func NewDecoder(r io.Reader) (*zstd.Decoder, error) {
	// One goroutine: decoding runs on the reader's own calls, so nothing
	// reads r after the caller stops reading.
	dec, err := zstd.NewReader(r, zstd.WithDecoderConcurrency(1))
	if err != nil {
		return nil, fmt.Errorf("starting zstd decoder: %w", err)
	}
	return dec, nil
}

// Digest is a SHA-256 and byte count.
type Digest struct {
	h hash.Hash
	n int64
}

func newDigest() *Digest { return &Digest{h: sha256.New()} }

func (d *Digest) add(p []byte) {
	d.h.Write(p)
	d.n += int64(len(p))
}

// Bytes returns the number of bytes seen.
func (d *Digest) Bytes() int64 { return d.n }

// SHA256 returns the hex SHA-256 of the bytes seen so far.
func (d *Digest) SHA256() string { return hex.EncodeToString(d.h.Sum(nil)) }

// HashWriter counts and hashes what passes through to w.
type HashWriter struct {
	w io.Writer
	*Digest
}

// NewHashWriter returns a HashWriter in front of w.
func NewHashWriter(w io.Writer) *HashWriter { return &HashWriter{w: w, Digest: newDigest()} }

func (h *HashWriter) Write(p []byte) (int, error) {
	n, err := h.w.Write(p)
	h.add(p[:n])
	return n, err
}

// HashReader counts and hashes what is read from r.
type HashReader struct {
	r io.Reader
	*Digest
}

// NewHashReader returns a HashReader over r.
func NewHashReader(r io.Reader) *HashReader { return &HashReader{r: r, Digest: newDigest()} }

func (h *HashReader) Read(p []byte) (int, error) {
	n, err := h.r.Read(p)
	h.add(p[:n])
	return n, err
}

// Writer is the backup side of the pipeline: data written to it is
// compressed, passed through the stage, counted and hashed, and written to
// the destination.
type Writer struct {
	enc   *zstd.Encoder
	stage io.WriteCloser
	hash  *HashWriter
}

// NewWriter builds the backup pipeline in front of dst.
func NewWriter(dst io.Writer, level int, stage Stage) (*Writer, error) {
	hw := NewHashWriter(dst)
	sw, err := stage.WrapWriter(hw)
	if err != nil {
		return nil, err
	}
	enc, err := NewEncoder(sw, level)
	if err != nil {
		return nil, err
	}
	return &Writer{enc: enc, stage: sw, hash: hw}, nil
}

func (w *Writer) Write(p []byte) (int, error) { return w.enc.Write(p) }

// Close flushes the encoder and the stage. Only after it succeeds are the
// stored bytes whole.
func (w *Writer) Close() error {
	if err := w.enc.Close(); err != nil {
		return fmt.Errorf("compressing: %w", err)
	}
	if err := w.stage.Close(); err != nil {
		return err
	}
	return nil
}

// Digest returns the size and hash of the stored bytes; read it after
// Close.
func (w *Writer) Digest() *Digest { return w.hash.Digest }

// Reader is the restore side: stored bytes from src are counted and hashed,
// passed through the stage and decompressed.
type Reader struct {
	dec  *zstd.Decoder
	hash *HashReader
}

// NewReader builds the restore pipeline over src.
func NewReader(src io.Reader, stage Stage) (*Reader, error) {
	hr := NewHashReader(src)
	sr, err := stage.WrapReader(hr)
	if err != nil {
		return nil, err
	}
	dec, err := NewDecoder(sr)
	if err != nil {
		return nil, err
	}
	return &Reader{dec: dec, hash: hr}, nil
}

func (r *Reader) Read(p []byte) (int, error) { return r.dec.Read(p) }

// Close releases the decoder.
func (r *Reader) Close() { r.dec.Close() }

// Digest returns the size and hash of the stored bytes read so far.
func (r *Reader) Digest() *Digest { return r.hash.Digest }

// Drain reads what is left of the stored bytes through the hash, without
// decoding it, so that Digest covers the whole object.
func (r *Reader) Drain() error {
	_, err := io.Copy(io.Discard, r.hash)
	return err
}
