package restore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"filippo.io/age"

	"github.com/tosinshada/pg-lifeboat/internal/config"
	"github.com/tosinshada/pg-lifeboat/internal/crypt"
	"github.com/tosinshada/pg-lifeboat/internal/manifest"
	"github.com/tosinshada/pg-lifeboat/internal/storage"
	"github.com/tosinshada/pg-lifeboat/internal/storage/storagetest"
	"github.com/tosinshada/pg-lifeboat/internal/stream"
)

func newIdentity(t *testing.T) *age.HybridIdentity {
	t.Helper()
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func encryptedSet(major int, recipients ...string) *manifest.Manifest {
	m := set(major, stored("a", "o"))
	m.Encryption = manifest.AgeEncryption(recipients)
	return m
}

func TestBuildEncryption(t *testing.T) {
	t.Parallel()
	a, b, other := newIdentity(t), newIdentity(t), newIdentity(t)
	ra, rb := a.Recipient().String(), b.Recipient().String()

	t.Run("unencrypted set ignores identities", func(t *testing.T) {
		t.Parallel()
		p, err := Build(set(17, stored("a", "o")), Options{Identities: []*age.HybridIdentity{other}}, target(17), RolesInput{})
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := p.Stage.(stream.Identity); !ok {
			t.Errorf("stage = %T, want stream.Identity", p.Stage)
		}
	})

	t.Run("one of several identities matches", func(t *testing.T) {
		t.Parallel()
		p, err := Build(encryptedSet(17, ra), Options{Identities: []*age.HybridIdentity{other, a}}, target(17), RolesInput{})
		if err != nil {
			t.Fatal(err)
		}
		st, ok := p.Stage.(crypt.Age)
		if !ok || len(st.Identities) != 1 || st.Identities[0] != a {
			t.Errorf("stage = %#v, want age with the matching identity only", p.Stage)
		}
	})

	refusals := []struct {
		name string
		m    *manifest.Manifest
		ids  []*age.HybridIdentity
		want []string
	}{
		{"no identity", encryptedSet(17, ra, rb), nil,
			[]string{crypt.ShortRecipient(ra), crypt.ShortRecipient(rb), "no identity is configured", config.EnvEncryptionIdentity}},
		{"wrong identity", encryptedSet(17, ra, rb), []*age.HybridIdentity{other},
			[]string{crypt.ShortRecipient(ra), crypt.ShortRecipient(rb), "none of the 1 configured identities"}},
	}
	for _, tt := range refusals {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := Build(tt.m, Options{Identities: tt.ids}, target(17), RolesInput{})
			if !IsRefusal(err) {
				t.Fatalf("err = %v, want a refusal", err)
			}
			for _, w := range tt.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("refusal lacks %q:\n%v", w, err)
				}
			}
			if strings.Contains(err.Error(), "AGE-SECRET-KEY") {
				t.Error("refusal contains an identity")
			}
		})
	}

	t.Run("unknown method", func(t *testing.T) {
		t.Parallel()
		m := set(17, stored("a", "o"))
		if err := json.Unmarshal([]byte(`{"method":"other"}`), &m.Encryption); err != nil {
			t.Fatal(err)
		}
		_, err := Build(m, Options{Identities: []*age.HybridIdentity{a}}, target(17), RolesInput{})
		if !IsRefusal(err) || !strings.Contains(err.Error(), "encrypted with other") || !strings.Contains(err.Error(), "newer or different pg-lifeboat") {
			t.Errorf("err = %v", err)
		}
	})

	t.Run("missing identity and missing database together", func(t *testing.T) {
		t.Parallel()
		_, err := Build(encryptedSet(17, ra), Options{Databases: []string{"nope"}}, target(17), RolesInput{})
		var r *Refusal
		if !errors.As(err, &r) || len(r.Problems) != 2 {
			t.Fatalf("err = %v, want two problems", err)
		}
		if !strings.Contains(err.Error(), "no identity is configured") || !strings.Contains(err.Error(), "not in set 2026-12-07T020000Z: nope") {
			t.Errorf("refusal:\n%v", err)
		}
	})

	t.Run("globals without identity gives one refusal", func(t *testing.T) {
		t.Parallel()
		_, err := Build(encryptedSet(17, ra), Options{Globals: GlobalsMissing}, target(17), RolesInput{})
		var r *Refusal
		if !errors.As(err, &r) || len(r.Problems) != 1 || !strings.Contains(r.Problems[0], "no identity") {
			t.Errorf("err = %v, want only the encryption refusal", err)
		}
	})
}

// newEncryptedFixture stores an encrypted set with databases a and b.
func newEncryptedFixture(t *testing.T, recipients ...*age.HybridIdentity) *fixture {
	t.Helper()
	f := newFixture(t)
	f.store = storagetest.NewMemory()
	rs := make([]*age.HybridRecipient, len(recipients))
	strs := make([]string, len(recipients))
	for i, id := range recipients {
		rs[i], strs[i] = id.Recipient(), id.Recipient().String()
	}
	f.m = storeSetWith(t, f.store, "2026-12-07T020000Z", crypt.Age{Recipients: rs}, manifest.AgeEncryption(strs), "a", "b")
	return f
}

func TestRestoreEncrypted(t *testing.T) {
	t.Parallel()
	a, b := newIdentity(t), newIdentity(t)
	f := newEncryptedFixture(t, a, b)
	f.cfg.Encryption.Identities = []*age.HybridIdentity{newIdentity(t), b}
	res, err := f.run(context.Background(), Options{Globals: GlobalsMissing})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Complete() || res.Restored() != 2 {
		t.Fatalf("restored %d, complete %v: %+v", res.Restored(), res.Complete(), res.Databases)
	}
	for _, r := range f.tools.runs {
		switch r.Tool {
		case "psql":
			if !strings.Contains(r.Input, "CREATE ROLE newbie;") {
				t.Errorf("psql input is not the decrypted roles file:\n%.200s", r.Input)
			}
		case "pg_restore":
			name := strings.TrimPrefix(strings.SplitN(r.Input, "\n", 2)[0], "PGDMP ")
			if r.Input != string(dumpContent(name)) {
				t.Errorf("pg_restore input for %q is not the decrypted dump", name)
			}
		}
	}
	if res.Roles.Created == nil {
		t.Errorf("roles outcome %+v", res.Roles)
	}
}

func TestRestoreEncryptedRefusals(t *testing.T) {
	t.Parallel()
	for name, ids := range map[string][]*age.HybridIdentity{
		"no identity":    nil,
		"wrong identity": {newIdentity(t)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			owner := newIdentity(t)
			f := newEncryptedFixture(t, owner)
			f.cfg.Encryption.Identities = ids
			_, err := f.run(context.Background(), Options{Globals: GlobalsReplace})
			if !IsRefusal(err) || !strings.Contains(err.Error(), crypt.ShortRecipient(owner.Recipient().String())) {
				t.Fatalf("err = %v, want a refusal naming the recipient", err)
			}
			if len(f.tools.runs) != 0 || len(f.target.calls) != 0 {
				t.Errorf("changed the target: tools %v, calls %v", f.tools.runs, f.target.calls)
			}
			for _, c := range f.store.Calls() {
				if strings.Contains(c, storage.GlobalsName) {
					t.Errorf("read the roles file of a set it cannot decrypt: %s", c)
				}
			}
		})
	}
}

func TestRestoreEncryptedTampered(t *testing.T) {
	t.Parallel()
	id := newIdentity(t)
	f := newEncryptedFixture(t, id)
	f.cfg.Encryption.Identities = []*age.HybridIdentity{id}

	// Flip a ciphertext byte of a and update the manifest to match, so only
	// authentication can catch it.
	key := layout.Key(f.m.SetID, storage.DatabaseKey("a"))
	stored, _ := f.store.Object(key)
	data := append([]byte(nil), stored...)
	data[len(data)-20] ^= 0x01
	f.store.SetObject(key, data)
	sum := sha256.Sum256(data)
	f.m.Databases[0].SHA256 = hex.EncodeToString(sum[:])
	mdata, err := manifest.Encode(f.m)
	if err != nil {
		t.Fatal(err)
	}
	f.store.SetObject(layout.Key(f.m.SetID, storage.ManifestName), mdata)

	res, err := f.run(context.Background(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	da, db := res.Databases[0], res.Databases[1]
	if da.Status != DBFailed || !strings.Contains(da.Error, "decrypting") || !strings.Contains(da.Error, "cannot be trusted") {
		t.Errorf("a: %+v", da)
	}
	if db.Status != DBRestored {
		t.Errorf("b: %+v", db)
	}
}
