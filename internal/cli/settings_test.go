package cli

import (
	"context"
	"strings"
	"testing"

	"github.com/tosinshada/pg-lifeboat/internal/config"
	"github.com/tosinshada/pg-lifeboat/internal/crypt"
)

func TestCheckBackupSettings(t *testing.T) {
	t.Parallel()
	h := newHarness(t, "a")
	p := newPings(t)
	a, b := newAgeIdentity(t), newAgeIdentity(t)
	h.vars[config.EnvSchedule] = "0 2 * * *"
	h.vars[config.EnvRetentionDaily] = "7"
	h.vars[config.EnvHeartbeatURL] = p.url()
	h.vars[config.EnvEncryptionRecipients] = a.Recipient().String() + "," + b.Recipient().String()
	r := h.run(context.Background(), "check")
	if r.code != ExitOK {
		t.Fatalf("exit %d\n%s", r.code, r.stderr)
	}
	want := "\nBackup settings:\n" +
		"  Schedule:    0 2 * * * (UTC); next run 2026-12-08 02:00 UTC\n" +
		"  Retention:   daily 7\n" +
		"  Heartbeat:   " + p.srv.URL + "\n" +
		"  Encryption:  age, 2 recipient(s)\n"
	if !strings.HasSuffix(r.stdout, want) {
		t.Errorf("stdout:\n%s\nwant suffix:\n%s", r.stdout, want)
	}
	if strings.Contains(r.stdout+r.stderr, heartbeatToken) {
		t.Error("output contains the heartbeat token")
	}
	if got := p.got(); len(got) != 0 {
		t.Errorf("check sent heartbeats: %v", got)
	}
}

func TestCheckScheduleTimeZone(t *testing.T) {
	t.Parallel()
	h := newHarness(t, "a")
	h.vars[config.EnvSchedule] = "30 1 * * mon-fri"
	h.vars[config.EnvTZ] = "America/New_York"
	r := h.run(context.Background(), "check")
	if r.code != ExitOK {
		t.Fatalf("exit %d\n%s", r.code, r.stderr)
	}
	// 2026-12-07 02:00 UTC is Sunday 21:00 in New York.
	if want := "  Schedule:    30 1 * * mon-fri (America/New_York); next run 2026-12-07 01:30 EST\n"; !strings.Contains(r.stdout, want) {
		t.Errorf("stdout lacks %q:\n%s", want, r.stdout)
	}
}

func TestListEncryptedSets(t *testing.T) {
	t.Parallel()
	h := newHarness(t, "a")
	id := newAgeIdentity(t)
	h.vars[config.EnvEncryptionRecipients] = id.Recipient().String()
	if r := h.run(context.Background(), "backup"); r.code != ExitOK {
		t.Fatalf("backup: exit %d\n%s", r.code, r.stderr)
	}
	delete(h.vars, config.EnvDatabaseURL)
	r := h.run(context.Background(), "list")
	if r.code != ExitOK {
		t.Fatalf("exit %d\n%s", r.code, r.stderr)
	}
	if !strings.Contains(r.stdout, "ENCRYPTION") || !strings.Contains(r.stdout, "17.12           age\n") {
		t.Errorf("list:\n%s", r.stdout)
	}
	r = h.run(context.Background(), "list", "--set", "2026-12-07T020000Z")
	if r.code != ExitOK {
		t.Fatalf("exit %d\n%s", r.code, r.stderr)
	}
	if want := "Encryption:  age, to " + crypt.ShortRecipient(id.Recipient().String()) + "\n"; !strings.Contains(r.stdout, want) {
		t.Errorf("list --set lacks %q:\n%s", want, r.stdout)
	}
	if h.disc.connects != 1 {
		t.Errorf("list connected to the server (%d connects in all)", h.disc.connects)
	}
}
