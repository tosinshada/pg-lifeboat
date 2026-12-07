package stream

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"testing"

	"github.com/klauspost/compress/zstd"
)

func TestRoundTrip(t *testing.T) {
	t.Parallel()
	// Random data with a compressible half.
	data := make([]byte, 3<<20)
	if _, err := rand.Read(data[:len(data)/2]); err != nil {
		t.Fatal(err)
	}
	for _, level := range []int{1, 3, 9, 19} {
		var stored bytes.Buffer
		w, err := NewWriter(&stored, level, Identity{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(w, bytes.NewReader(data)); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(stored.Bytes())
		if got := w.Digest().SHA256(); got != hex.EncodeToString(sum[:]) {
			t.Errorf("level %d: recorded hash %s differs from the stored bytes' hash", level, got)
		}
		if w.Digest().Bytes() != int64(stored.Len()) {
			t.Errorf("level %d: recorded size %d, stored %d", level, w.Digest().Bytes(), stored.Len())
		}
		if stored.Len() >= len(data) {
			t.Errorf("level %d: output %d bytes is not compressed", level, stored.Len())
		}

		r, err := NewReader(bytes.NewReader(stored.Bytes()), Identity{})
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(r)
		r.Close()
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, data) {
			t.Errorf("level %d: round trip differs", level)
		}
		if r.Digest().SHA256() != hex.EncodeToString(sum[:]) || r.Digest().Bytes() != int64(stored.Len()) {
			t.Errorf("level %d: read-side digest differs", level)
		}
	}
}

func TestLevelMapping(t *testing.T) {
	t.Parallel()
	tests := map[int]zstd.EncoderLevel{
		1: zstd.SpeedFastest, 3: zstd.SpeedDefault, 5: zstd.SpeedDefault,
		6: zstd.SpeedBetterCompression, 9: zstd.SpeedBetterCompression,
		10: zstd.SpeedBestCompression, 19: zstd.SpeedBestCompression,
	}
	for level, want := range tests {
		if got := EncoderLevel(level); got != want {
			t.Errorf("EncoderLevel(%d) = %v, want %v", level, got, want)
		}
	}
}

func TestIdentityStage(t *testing.T) {
	t.Parallel()
	var b bytes.Buffer
	w, _ := Identity{}.WrapWriter(&b)
	_, _ = w.Write([]byte("x"))
	if err := w.Close(); err != nil || b.String() != "x" {
		t.Errorf("identity writer: %q, %v", b.String(), err)
	}
	r, _ := Identity{}.WrapReader(bytes.NewReader([]byte("y")))
	got, _ := io.ReadAll(r)
	if string(got) != "y" {
		t.Errorf("identity reader: %q", got)
	}
}
