package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"filippo.io/age"

	"github.com/tosinshada/pg-lifeboat/internal/config"
	"github.com/tosinshada/pg-lifeboat/internal/crypt"
	"github.com/tosinshada/pg-lifeboat/internal/manifest"
	"github.com/tosinshada/pg-lifeboat/internal/storage"
	"github.com/tosinshada/pg-lifeboat/internal/stream"
)

const heartbeatToken = "hb-token-1234"

// pings records heartbeat requests.
type pings struct {
	mu   sync.Mutex
	srv  *httptest.Server
	uris []string
}

func newPings(t *testing.T) *pings {
	t.Helper()
	p := &pings{}
	p.srv = httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		p.uris = append(p.uris, r.URL.Path)
		p.mu.Unlock()
	}))
	t.Cleanup(p.srv.Close)
	return p
}

func (p *pings) url() string { return p.srv.URL + "/ping/" + heartbeatToken }

func (p *pings) got() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.uris...)
}

func (p *pings) want(t *testing.T, ok bool) {
	t.Helper()
	want := "/ping/" + heartbeatToken
	if !ok {
		want += "/fail"
	}
	if got := p.got(); len(got) != 1 || got[0] != want {
		t.Errorf("heartbeats = %v, want [%s]", got, want)
	}
}

func layoutOf() storage.Layout { return storage.Layout{Prefix: "pg", Server: "prod-main"} }

func newAgeIdentity(t *testing.T) *age.HybridIdentity {
	t.Helper()
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func readManifest(t *testing.T, h *harness, id string) *manifest.Manifest {
	t.Helper()
	data, ok := h.store.Object(layoutOf().Key(id, storage.ManifestName))
	if !ok {
		t.Fatalf("no manifest for %s", id)
	}
	m, err := manifest.Decode(id, data)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestEncryptedBackup(t *testing.T) {
	t.Parallel()
	h := newHarness(t, "a", "b")
	id := newAgeIdentity(t)
	h.vars[config.EnvEncryptionRecipients] = id.Recipient().String()
	r := h.run(context.Background(), "backup")
	if r.code != ExitOK {
		t.Fatalf("exit %d\n%s", r.code, r.stderr)
	}
	if !strings.Contains(r.stdout, "Encryption:  age, 1 recipient(s)") {
		t.Errorf("summary lacks the encryption line:\n%s", r.stdout)
	}
	if strings.Contains(r.stderr, config.EnvEncryptionIdentity) {
		t.Errorf("identity warning without an identity:\n%s", r.stderr)
	}
	m := readManifest(t, h, "2026-12-07T020000Z")
	if m.Encryption.Method != manifest.EncryptionAge || len(m.Encryption.Recipients) != 1 || m.Encryption.Recipients[0] != id.Recipient().String() {
		t.Errorf("manifest encryption = %+v", m.Encryption)
	}
	check := func(key string, bytesWant int64, shaWant string, contains string) {
		stored, _ := h.store.Object(layoutOf().Key(m.SetID, key))
		sum := sha256.Sum256(stored)
		if int64(len(stored)) != bytesWant || hex.EncodeToString(sum[:]) != shaWant {
			t.Errorf("%s: manifest size/hash do not match the stored ciphertext", key)
		}
		rd, err := stream.NewReader(bytes.NewReader(stored), crypt.Age{Identities: []*age.HybridIdentity{id}})
		if err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		plain, err := io.ReadAll(rd)
		rd.Close()
		if err != nil || !strings.Contains(string(plain), contains) {
			t.Errorf("%s: decrypted %q (%v)", key, plain, err)
		}
	}
	check(m.Globals.Key, m.Globals.Bytes, m.Globals.SHA256, "CREATE ROLE o;")
	for _, d := range m.Databases {
		check(d.Key, d.Bytes, d.SHA256, "data "+d.Name)
	}
}

func TestIdentityWarningOnBackup(t *testing.T) {
	t.Parallel()
	h := newHarness(t, "a")
	id := newAgeIdentity(t)
	h.vars[config.EnvEncryptionRecipients] = id.Recipient().String()
	h.vars[config.EnvEncryptionIdentity] = id.String()
	r := h.run(context.Background(), "backup")
	if r.code != ExitOK {
		t.Fatalf("exit %d\n%s", r.code, r.stderr)
	}
	if !strings.Contains(r.stderr, "do not give the identity to the backup container") {
		t.Errorf("no identity warning:\n%s", r.stderr)
	}
	if strings.Contains(r.stdout+r.stderr, id.String()) {
		t.Error("output contains the identity")
	}
}

func TestRetentionAfterBackup(t *testing.T) {
	t.Parallel()
	h := newHarness(t, "a")
	h.vars[config.EnvRetentionCount] = "2"
	for _, id := range []string{"2026-12-04T020000Z", "2026-12-05T020000Z", "2026-12-06T020000Z"} {
		putSet(t, h.store, id, manifest.StatusComplete, okDB("a", 10))
		h.store.SetObject(layoutOf().Key(id, storage.DatabaseKey("a")), []byte("dump"))
	}
	r := h.run(context.Background(), "backup")
	if r.code != ExitOK {
		t.Fatalf("exit %d\n%s", r.code, r.stderr)
	}
	if !strings.Contains(r.stdout, "Retention:   2 set(s) deleted") {
		t.Errorf("summary lacks the retention line:\n%s", r.stdout)
	}
	for _, k := range h.store.Keys() {
		if strings.Contains(k, "2026-12-04") || strings.Contains(k, "2026-12-05") {
			t.Errorf("not deleted: %s", k)
		}
	}
	if !strings.Contains(r.stderr, "backup set deleted") || !strings.Contains(r.stderr, "set=2026-12-04T020000Z") {
		t.Errorf("deletions not logged:\n%s", r.stderr)
	}
	// The manifest is written before anything is deleted.
	calls := strings.Join(h.store.Calls(), "\n")
	if strings.Index(calls, "put pg/prod-main/2026-12-07T020000Z/manifest.json") > strings.Index(calls, "delete ") {
		t.Errorf("deleted before the manifest was written:\n%s", calls)
	}
}

func TestRetentionOffDeletesNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t, "a")
	for _, id := range []string{"2026-11-04T020000Z", "2026-11-05T020000Z"} {
		putSet(t, h.store, id, manifest.StatusComplete, okDB("a", 10))
	}
	r := h.run(context.Background(), "backup")
	if r.code != ExitOK || strings.Contains(r.stdout, "Retention:") {
		t.Fatalf("exit %d\n%s", r.code, r.stdout)
	}
	for _, c := range h.store.Calls() {
		if strings.HasPrefix(c, "delete") || strings.HasPrefix(c, "list") {
			t.Errorf("unexpected call without retention: %s", c)
		}
	}
}

func TestRetentionFailureAfterCompleteRun(t *testing.T) {
	t.Parallel()
	h := newHarness(t, "a")
	p := newPings(t)
	h.vars[config.EnvHeartbeatURL] = p.url()
	h.vars[config.EnvRetentionCount] = "1"
	putSet(t, h.store, "2026-12-01T020000Z", manifest.StatusComplete, okDB("a", 10))
	h.store.FailDelete = func(string) error { return errors.New("AccessDenied") }
	r := h.run(context.Background(), "backup")
	if r.code != ExitFailure {
		t.Errorf("exit %d, want 1", r.code)
	}
	if !strings.Contains(r.stdout, "Status:      complete") || !strings.Contains(r.stdout, "Retention:   failed (0 set(s) deleted)") {
		t.Errorf("summary:\n%s", r.stdout)
	}
	for _, want := range []string{"was stored with status complete, but retention failed", "manifest.json", "AccessDenied"} {
		if !strings.Contains(r.stderr, want) {
			t.Errorf("stderr lacks %q:\n%s", want, r.stderr)
		}
	}
	p.want(t, false)
}

func TestHeartbeatOutcomes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		setup func(h *harness)
		ok    bool
		code  int
	}{
		{name: "complete", ok: true, code: ExitOK},
		{name: "partial", setup: func(h *harness) { h.failDB["b"] = true }, code: ExitPartial},
		{name: "failed", setup: func(h *harness) { h.failDB["a"], h.failDB["b"] = true, true }, code: ExitFailure},
		{name: "manifest write fails", setup: func(h *harness) {
			h.store.FailPut = func(string) error { return errors.New("denied") }
		}, code: ExitFailure},
		{name: "server unreachable", setup: func(h *harness) { h.disc.err = errors.New("connection refused") }, code: ExitFailure},
		{name: "storage unavailable", setup: func(h *harness) { h.storeErr = storage.ErrNoCredentials }, code: ExitFailure},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, "a", "b")
			p := newPings(t)
			h.vars[config.EnvHeartbeatURL] = p.url()
			if tt.setup != nil {
				tt.setup(h)
			}
			r := h.run(context.Background(), "backup")
			if r.code != tt.code {
				t.Errorf("exit %d, want %d\n%s", r.code, tt.code, r.stderr)
			}
			p.want(t, tt.ok)
			if strings.Contains(r.stdout+r.stderr, heartbeatToken) {
				t.Errorf("output contains the heartbeat token:\n%s", r.stderr)
			}
		})
	}
}

func TestNoHeartbeatOnConfigurationError(t *testing.T) {
	t.Parallel()
	h := newHarness(t, "a")
	p := newPings(t)
	h.vars[config.EnvHeartbeatURL] = p.url()
	h.vars[config.EnvCompressionLevel] = "99"
	r := h.run(context.Background(), "backup")
	if r.code != ExitUsage {
		t.Errorf("exit %d", r.code)
	}
	if got := p.got(); len(got) != 0 {
		t.Errorf("heartbeats = %v, want none", got)
	}
}

func TestHeartbeatDeliveryFailureKeepsExitCode(t *testing.T) {
	t.Parallel()
	h := newHarness(t, "a")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) }))
	t.Cleanup(srv.Close)
	h.vars[config.EnvHeartbeatURL] = srv.URL + "/ping/" + heartbeatToken
	r := h.run(context.Background(), "backup")
	if r.code != ExitOK {
		t.Errorf("exit %d", r.code)
	}
	if !strings.Contains(r.stderr, "heartbeat not delivered") || strings.Contains(r.stderr, heartbeatToken) {
		t.Errorf("stderr:\n%s", r.stderr)
	}
}

func TestInterruptedRunSendsFailureHeartbeat(t *testing.T) {
	t.Parallel()
	h := newHarness(t, "a", "b", "c")
	p := newPings(t)
	h.vars[config.EnvHeartbeatURL] = p.url()
	h.vars[config.EnvRetentionCount] = "1"
	putSet(t, h.store, "2026-12-01T020000Z", manifest.StatusComplete, okDB("a", 10))
	ctx, cancel := context.WithCancel(context.Background())
	h.blockDB = "b"
	h.onBlock = cancel
	r := h.run(ctx, "backup")
	if r.code == ExitOK {
		t.Error("exit code 0 after an interruption")
	}
	p.want(t, false)
	for _, c := range h.store.Calls() {
		if strings.HasPrefix(c, "delete") || strings.HasPrefix(c, "listkeys") {
			t.Errorf("retention ran after an interruption: %s", c)
		}
	}
}
