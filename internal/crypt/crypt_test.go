package crypt

import (
	"bytes"
	"crypto/rand"
	"errors"
	"io"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"filippo.io/age"

	"github.com/tosinshada/pg-lifeboat/internal/stream"
)

func identity(t *testing.T) *age.HybridIdentity {
	t.Helper()
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func randomBytes(t *testing.T, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}

// encrypt runs data through the backup pipeline (zstd, age, hash).
func encrypt(t *testing.T, data []byte, recipients ...*age.HybridRecipient) ([]byte, *stream.Digest) {
	t.Helper()
	var stored bytes.Buffer
	w, err := stream.NewWriter(&stored, 3, Age{Recipients: recipients})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return stored.Bytes(), w.Digest()
}

func decrypt(stored []byte, ids ...*age.HybridIdentity) ([]byte, error) {
	r, err := stream.NewReader(bytes.NewReader(stored), Age{Identities: ids})
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return io.ReadAll(r)
}

func TestRoundTrip(t *testing.T) {
	t.Parallel()
	a, b := identity(t), identity(t)
	data := append(randomBytes(t, 300<<10), bytes.Repeat([]byte("compressible "), 10000)...)

	stored, digest := encrypt(t, data, a.Recipient(), b.Recipient())
	if digest.Bytes() != int64(len(stored)) {
		t.Errorf("digest covers %d bytes, stored %d", digest.Bytes(), len(stored))
	}
	if !bytes.HasPrefix(stored, []byte("age-encryption.org/v1\n")) {
		t.Error("stored bytes are not an age file")
	}
	for name, id := range map[string]*age.HybridIdentity{"first": a, "second": b} {
		got, err := decrypt(stored, id)
		if err != nil {
			t.Fatalf("%s identity: %v", name, err)
		}
		if !bytes.Equal(got, data) {
			t.Errorf("%s identity: data differs", name)
		}
	}

	// Decrypted with age alone, the content is a zstd stream.
	plain, err := age.Decrypt(bytes.NewReader(stored), a)
	if err != nil {
		t.Fatal(err)
	}
	head := make([]byte, 4)
	if _, err := io.ReadFull(plain, head); err != nil || !bytes.Equal(head, []byte{0x28, 0xb5, 0x2f, 0xfd}) {
		t.Errorf("decrypted head = %x, want the zstd magic", head)
	}
}

func TestWrongIdentity(t *testing.T) {
	t.Parallel()
	stored, _ := encrypt(t, []byte("data"), identity(t).Recipient())
	_, err := decrypt(stored, identity(t))
	var de *DecryptError
	if !errors.As(err, &de) {
		t.Fatalf("err = %v, want a DecryptError", err)
	}
}

func TestTamperedCiphertextFailsAuthentication(t *testing.T) {
	t.Parallel()
	id := identity(t)
	stored, _ := encrypt(t, randomBytes(t, 200<<10), id.Recipient())
	stored[len(stored)/2] ^= 0x01
	_, err := decrypt(stored, id)
	var de *DecryptError
	if !errors.As(err, &de) {
		t.Fatalf("err = %v, want a DecryptError", err)
	}
	if want := "cannot be trusted"; !bytes.Contains([]byte(err.Error()), []byte(want)) {
		t.Errorf("error %q lacks %q", err, want)
	}
}

func TestWrongDirection(t *testing.T) {
	t.Parallel()
	if _, err := (Age{}).WrapWriter(io.Discard); !errors.Is(err, ErrNoRecipients) {
		t.Errorf("WrapWriter without recipients: %v", err)
	}
	if _, err := (Age{}).WrapReader(bytes.NewReader(nil)); !errors.Is(err, ErrNoIdentities) {
		t.Errorf("WrapReader without identities: %v", err)
	}
}

func TestMatching(t *testing.T) {
	t.Parallel()
	a, b, c := identity(t), identity(t), identity(t)
	got := Matching([]*age.HybridIdentity{a, b, c}, []string{b.Recipient().String(), "age1other"})
	if len(got) != 1 || got[0] != b {
		t.Errorf("Matching = %v", got)
	}
	if got := Matching([]*age.HybridIdentity{a}, []string{c.Recipient().String()}); len(got) != 0 {
		t.Errorf("Matching = %v, want none", got)
	}
}

// generator yields n pseudo-random bytes without holding them.
type generator struct{ left int64 }

func (g *generator) Read(p []byte) (int, error) {
	if g.left <= 0 {
		return 0, io.EOF
	}
	n := min(int64(len(p)), g.left)
	for i := range p[:n] {
		p[i] = byte(i*7 + int(g.left))
	}
	g.left -= n
	return int(n), nil
}

func TestBoundedMemory(t *testing.T) {
	id := identity(t)
	var peak atomic.Uint64
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		var ms runtime.MemStats
		for {
			select {
			case <-done:
				return
			case <-time.After(2 * time.Millisecond):
				runtime.ReadMemStats(&ms)
				if ms.HeapInuse > peak.Load() {
					peak.Store(ms.HeapInuse)
				}
			}
		}
	}()
	runtime.GC()
	var base runtime.MemStats
	runtime.ReadMemStats(&base)

	w, err := stream.NewWriter(io.Discard, 1, Age{Recipients: []*age.HybridRecipient{id.Recipient()}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(w, &generator{left: 100 << 20}); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	close(done)
	wg.Wait()
	if grew := int64(peak.Load()) - int64(base.HeapInuse); grew > 48<<20 {
		t.Errorf("heap grew by %d MiB while streaming 100 MiB", grew>>20)
	}
}

func TestShortRecipient(t *testing.T) {
	t.Parallel()
	r := identity(t).Recipient().String()
	short := ShortRecipient(r)
	if len(r) < 1000 || !strings.HasPrefix(short, r[:20]) || !strings.HasSuffix(short, "…"+r[len(r)-8:]) || len(short) > 40 {
		t.Errorf("ShortRecipient(%d chars) = %q", len(r), short)
	}
	if got := ShortRecipient("age1short"); got != "age1short" {
		t.Errorf("a short value changed: %q", got)
	}
	if got := ShortRecipients([]string{"a", "b"}); got != "a, b" {
		t.Errorf("ShortRecipients = %q", got)
	}
}
