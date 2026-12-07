// Package crypt encrypts stored objects with age. It provides a
// stream.Stage: on backup the compressed bytes are encrypted to the
// recipients, on restore the stored bytes are decrypted and authenticated
// with the identities.
package crypt

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"filippo.io/age"
)

// Age is the age stage, with post-quantum hybrid (ML-KEM-768 + X25519)
// keys. Backups need only Recipients and restores only Identities.
type Age struct {
	Recipients []*age.HybridRecipient
	Identities []*age.HybridIdentity
}

// ErrNoRecipients and ErrNoIdentities report a stage used in the direction
// it was not configured for.
var (
	ErrNoRecipients = errors.New("encryption: no recipients configured")
	ErrNoIdentities = errors.New("decryption: no identity configured")
)

// WrapWriter implements stream.Stage: data written is encrypted to every
// recipient. Close finishes the last chunk.
func (a Age) WrapWriter(w io.Writer) (io.WriteCloser, error) {
	if len(a.Recipients) == 0 {
		return nil, ErrNoRecipients
	}
	rs := make([]age.Recipient, len(a.Recipients))
	for i, r := range a.Recipients {
		rs[i] = r
	}
	wc, err := age.Encrypt(w, rs...)
	if err != nil {
		return nil, fmt.Errorf("encryption: %w", err)
	}
	return wc, nil
}

// WrapReader implements stream.Stage. It reads the age header at once, so
// an identity that does not match fails here; corruption later in the
// stream fails the read that reaches it. Every failure is a *DecryptError.
func (a Age) WrapReader(r io.Reader) (io.Reader, error) {
	if len(a.Identities) == 0 {
		return nil, ErrNoIdentities
	}
	ids := make([]age.Identity, len(a.Identities))
	for i, id := range a.Identities {
		ids[i] = id
	}
	dr, err := age.Decrypt(r, ids...)
	if err != nil {
		return nil, &DecryptError{Err: err}
	}
	return &reader{r: dr}, nil
}

type reader struct{ r io.Reader }

func (r *reader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		var de *DecryptError
		if !errors.As(err, &de) {
			err = &DecryptError{Err: err}
		}
	}
	return n, err
}

// DecryptError is an object that could not be decrypted or authenticated.
// Nothing read from it can be trusted.
type DecryptError struct {
	Err error
}

func (e *DecryptError) Error() string {
	return fmt.Sprintf("decrypting: %v; the object cannot be trusted", e.Err)
}

func (e *DecryptError) Unwrap() error { return e.Err }

// Matching returns the identities whose recipient is in recipients, the
// age1… strings a manifest records.
func Matching(ids []*age.HybridIdentity, recipients []string) []*age.HybridIdentity {
	want := make(map[string]bool, len(recipients))
	for _, r := range recipients {
		want[r] = true
	}
	var out []*age.HybridIdentity
	for _, id := range ids {
		if want[id.Recipient().String()] {
			out = append(out, id)
		}
	}
	return out
}

// ShortRecipient shortens a recipient for display: post-quantum recipients
// are about 1,950 characters long. The start and end identify the key.
func ShortRecipient(r string) string {
	const head, tail = 20, 8
	if len(r) <= head+tail+1 {
		return r
	}
	return r[:head] + "…" + r[len(r)-tail:]
}

// ShortRecipients shortens each recipient and joins them with commas.
func ShortRecipients(rs []string) string {
	out := make([]string, len(rs))
	for i, r := range rs {
		out[i] = ShortRecipient(r)
	}
	return strings.Join(out, ", ")
}
