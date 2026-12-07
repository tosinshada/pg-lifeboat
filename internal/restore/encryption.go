package restore

import (
	"fmt"

	"filippo.io/age"

	"github.com/tosinshada/pg-lifeboat/internal/config"
	"github.com/tosinshada/pg-lifeboat/internal/crypt"
	"github.com/tosinshada/pg-lifeboat/internal/manifest"
	"github.com/tosinshada/pg-lifeboat/internal/stream"
)

// Decryption returns the stage that reads the set's stored objects: the
// identity stage for an unencrypted set, which ignores ids, and an age
// decrypter with the matching identities for an encrypted one. The error is
// why the set cannot be read with ids; it becomes a refusal.
func Decryption(m *manifest.Manifest, ids []*age.HybridIdentity) (stream.Stage, error) {
	enc := m.Encryption
	switch {
	case enc.IsNone():
		return stream.Identity{}, nil
	case !enc.Known():
		method := enc.MethodName()
		if method == "" {
			method = "an unrecognised form"
		}
		return nil, fmt.Errorf("set %s is encrypted with %s, which this pg-lifeboat cannot read; "+
			"it was written by a newer or different pg-lifeboat", m.SetID, method)
	}
	recipients := crypt.ShortRecipients(enc.Recipients)
	if len(ids) == 0 {
		return nil, fmt.Errorf("set %s is encrypted to %s and no identity is configured; set %s or %s_FILE to an identity of one of these recipients",
			m.SetID, recipients, config.EnvEncryptionIdentity, config.EnvEncryptionIdentity)
	}
	match := crypt.Matching(ids, enc.Recipients)
	if len(match) == 0 {
		return nil, fmt.Errorf("set %s is encrypted to %s and none of the %d configured identities belongs to these recipients",
			m.SetID, recipients, len(ids))
	}
	return crypt.Age{Identities: match}, nil
}
