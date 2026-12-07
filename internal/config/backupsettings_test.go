package config

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
)

func backupVars(extra map[string]string) map[string]string {
	vars := map[string]string{EnvDatabaseURL: testURL, EnvS3Bucket: "backups"}
	for k, v := range extra {
		vars[k] = v
	}
	return vars
}

func loadProfile(t *testing.T, vars map[string]string, p Profile) (*Config, *Error) {
	t.Helper()
	cfg, err := Load(env(vars), p)
	if err == nil {
		return cfg, nil
	}
	var cerr *Error
	if !errors.As(err, &cerr) {
		t.Fatalf("error %T is not *config.Error: %v", err, err)
	}
	return nil, cerr
}

func wantProblem(t *testing.T, cerr *Error, parts ...string) {
	t.Helper()
	if cerr == nil {
		t.Fatalf("expected a configuration error containing %q", parts)
	}
	for _, p := range cerr.Problems {
		ok := true
		for _, part := range parts {
			if !strings.Contains(p, part) {
				ok = false
			}
		}
		if ok {
			return
		}
	}
	t.Errorf("no problem contains all of %q; problems: %q", parts, cerr.Problems)
}

func TestBackupSettingsDefaults(t *testing.T) {
	t.Parallel()
	cfg := mustLoad(t, map[string]string{EnvDatabaseURL: testURL})
	if cfg.Schedule != nil || cfg.Retention.Configured() || cfg.Heartbeat.IsSet() || cfg.Encryption.Enabled() ||
		cfg.Encryption.HasIdentity() || cfg.IdentityGiven {
		t.Errorf("backup settings configured by default: %v", cfg)
	}
	if got := cfg.Retention.String(); got != "off" {
		t.Errorf("retention = %q, want off", got)
	}
}

func TestSchedule(t *testing.T) {
	t.Parallel()

	t.Run("parsed in UTC by default", func(t *testing.T) {
		cfg, cerr := loadProfile(t, backupVars(map[string]string{EnvSchedule: "0 2 * * *"}), ProfileSchedule)
		if cerr != nil {
			t.Fatal(cerr)
		}
		if cfg.Schedule.Location() != time.UTC {
			t.Errorf("location = %v, want UTC", cfg.Schedule.Location())
		}
	})

	t.Run("time zone from TZ", func(t *testing.T) {
		for _, tz := range []string{"Europe/Berlin", ":Europe/Berlin"} {
			cfg, cerr := loadProfile(t, backupVars(map[string]string{EnvSchedule: "0 2 * * *", EnvTZ: tz}), ProfileSchedule)
			if cerr != nil {
				t.Fatal(cerr)
			}
			if got := cfg.Schedule.Location().String(); got != "Europe/Berlin" {
				t.Errorf("TZ=%s: location = %s", tz, got)
			}
		}
	})

	t.Run("required by schedule", func(t *testing.T) {
		_, cerr := loadProfile(t, backupVars(nil), ProfileSchedule)
		wantProblem(t, cerr, EnvSchedule, "required", "backup command")
	})

	t.Run("not required by backup", func(t *testing.T) {
		if _, cerr := loadProfile(t, backupVars(nil), ProfileBackup); cerr != nil {
			t.Fatal(cerr)
		}
	})

	t.Run("six fields", func(t *testing.T) {
		_, cerr := loadProfile(t, backupVars(map[string]string{EnvSchedule: "0 0 2 * * *"}), ProfileSchedule)
		wantProblem(t, cerr, EnvSchedule, "expected 5 fields")
	})

	t.Run("never matches", func(t *testing.T) {
		_, cerr := loadProfile(t, backupVars(map[string]string{EnvSchedule: "0 0 30 feb *"}), ProfileSchedule)
		wantProblem(t, cerr, EnvSchedule, "never matches")
	})

	t.Run("unknown time zone", func(t *testing.T) {
		_, cerr := loadProfile(t, backupVars(map[string]string{EnvSchedule: "0 2 * * *", EnvTZ: "Mars/Olympus"}), ProfileSchedule)
		wantProblem(t, cerr, EnvTZ, "Mars/Olympus")
	})

	t.Run("TZ ignored without a schedule", func(t *testing.T) {
		if _, cerr := loadProfile(t, backupVars(map[string]string{EnvTZ: "Mars/Olympus"}), ProfileBackup); cerr != nil {
			t.Fatal(cerr)
		}
	})

	t.Run("validated for other commands when set", func(t *testing.T) {
		_, cerr := loadProfile(t, backupVars(map[string]string{EnvSchedule: "nonsense"}), ProfileBackup)
		wantProblem(t, cerr, EnvSchedule)
	})
}

func TestRetentionSettings(t *testing.T) {
	t.Parallel()

	cfg, cerr := loadProfile(t, backupVars(map[string]string{
		EnvRetentionCount: "7", EnvRetentionDays: " 30 ", EnvRetentionDaily: "7", EnvRetentionWeekly: "4", EnvRetentionMonthly: "6",
	}), ProfileBackup)
	if cerr != nil {
		t.Fatal(cerr)
	}
	want := Retention{Count: 7, Days: 30, Daily: 7, Weekly: 4, Monthly: 6}
	if cfg.Retention != want {
		t.Errorf("retention = %+v, want %+v", cfg.Retention, want)
	}
	if got := cfg.Retention.String(); got != "count 7, days 30, daily 7, weekly 4, monthly 6" {
		t.Errorf("String = %q", got)
	}

	for _, tc := range []struct{ name, value string }{
		{"not a number", "seven"}, {"zero", "0"}, {"negative", "-1"}, {"too large", "100001"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, cerr := loadProfile(t, backupVars(map[string]string{EnvRetentionDaily: tc.value}), ProfileBackup)
			wantProblem(t, cerr, EnvRetentionDaily, "from 1 to 100000")
		})
	}

	t.Run("prune needs a rule", func(t *testing.T) {
		vars := map[string]string{EnvS3Bucket: "backups", EnvServerName: "prod"}
		_, cerr := loadProfile(t, vars, ProfilePrune)
		wantProblem(t, cerr, "no retention rule is configured")
	})

	t.Run("prune without a database server", func(t *testing.T) {
		vars := map[string]string{EnvS3Bucket: "backups", EnvServerName: "prod", EnvRetentionCount: "3"}
		if _, cerr := loadProfile(t, vars, ProfilePrune); cerr != nil {
			t.Fatal(cerr)
		}
	})

	t.Run("prune with an invalid rule reports it once", func(t *testing.T) {
		vars := map[string]string{EnvS3Bucket: "backups", EnvServerName: "prod", EnvRetentionCount: "x"}
		_, cerr := loadProfile(t, vars, ProfilePrune)
		if cerr == nil || len(cerr.Problems) != 1 {
			t.Fatalf("problems = %v, want one", cerr)
		}
	})
}

const heartbeatSecret = "0f3a-secret-token"

func TestHeartbeatSettings(t *testing.T) {
	t.Parallel()

	t.Run("valid", func(t *testing.T) {
		cfg, cerr := loadProfile(t, backupVars(map[string]string{EnvHeartbeatURL: "https://hc-ping.com/" + heartbeatSecret + "?x=1"}), ProfileBackup)
		if cerr != nil {
			t.Fatal(cerr)
		}
		if got := cfg.Heartbeat.String(); got != "https://hc-ping.com" {
			t.Errorf("String = %q", got)
		}
		if got := cfg.Heartbeat.URL().String(); got != "https://hc-ping.com/"+heartbeatSecret+"?x=1" {
			t.Errorf("URL = %q", got)
		}
	})

	t.Run("from file", func(t *testing.T) {
		path := writeFile(t, "https://hc-ping.com/"+heartbeatSecret+"\n")
		cfg, cerr := loadProfile(t, backupVars(map[string]string{EnvHeartbeatURL + FileSuffix: path}), ProfileBackup)
		if cerr != nil {
			t.Fatal(cerr)
		}
		if got := cfg.Heartbeat.URL().Path; got != "/"+heartbeatSecret {
			t.Errorf("path = %q", got)
		}
	})

	for _, value := range []string{"hc-ping.com/" + heartbeatSecret, "ftp://hc-ping.com/" + heartbeatSecret, "https:///" + heartbeatSecret, "mailto:" + heartbeatSecret} {
		t.Run("invalid "+value, func(t *testing.T) {
			_, cerr := loadProfile(t, backupVars(map[string]string{EnvHeartbeatURL: value}), ProfileBackup)
			wantProblem(t, cerr, EnvHeartbeatURL, "http or https URL")
			if strings.Contains(cerr.Error(), heartbeatSecret) {
				t.Errorf("error echoes the URL: %v", cerr)
			}
		})
	}
}

func newIdentity(t *testing.T) *age.HybridIdentity {
	t.Helper()
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// keygenFile renders an identity as age-keygen writes it.
func keygenFile(id *age.HybridIdentity) string {
	return fmt.Sprintf("# created: 2026-12-07T10:00:00Z\n# public key: %s\n%s\n", id.Recipient(), id)
}

func TestEncryptionSettings(t *testing.T) {
	t.Parallel()
	a, b := newIdentity(t), newIdentity(t)

	t.Run("recipients", func(t *testing.T) {
		value := fmt.Sprintf(" %s , %s,%s ", a.Recipient(), b.Recipient(), a.Recipient())
		cfg, cerr := loadProfile(t, backupVars(map[string]string{EnvEncryptionRecipients: value}), ProfileBackup)
		if cerr != nil {
			t.Fatal(cerr)
		}
		got := cfg.Encryption.RecipientStrings()
		if len(got) != 2 || got[0] != a.Recipient().String() || got[1] != b.Recipient().String() {
			t.Errorf("recipients = %v", got)
		}
		if !cfg.Encryption.Enabled() {
			t.Error("encryption not enabled")
		}
	})

	t.Run("SSH recipient rejected", func(t *testing.T) {
		value := a.Recipient().String() + ",ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGb1"
		_, cerr := loadProfile(t, backupVars(map[string]string{EnvEncryptionRecipients: value}), ProfileBackup)
		wantProblem(t, cerr, EnvEncryptionRecipients, "entry 2", "not an age post-quantum recipient")
	})

	t.Run("classic keys rejected", func(t *testing.T) {
		classic, err := age.GenerateX25519Identity() //nolint:staticcheck // a classic key, to check that it is rejected
		if err != nil {
			t.Fatal(err)
		}
		_, cerr := loadProfile(t, backupVars(map[string]string{
			EnvEncryptionRecipients: a.Recipient().String() + "," + classic.Recipient().String(),
		}), ProfileBackup)
		wantProblem(t, cerr, EnvEncryptionRecipients, "entry 2", "classic X25519 recipient", "age1pq1")
		_, cerr = loadProfile(t, backupVars(map[string]string{EnvEncryptionIdentity: keygenFile(a) + classic.String() + "\n"}), ProfileRestore(""))
		wantProblem(t, cerr, EnvEncryptionIdentity, "line 4", "classic X25519 identity", "AGE-SECRET-KEY-PQ-1")
		if strings.Contains(cerr.Error(), classic.String()[20:40]) {
			t.Errorf("error contains part of the identity: %v", cerr)
		}
	})

	t.Run("identity file as written by age-keygen", func(t *testing.T) {
		path := writeFile(t, keygenFile(a))
		cfg, cerr := loadProfile(t, backupVars(map[string]string{EnvEncryptionIdentity + FileSuffix: path}), ProfileRestore(""))
		if cerr != nil {
			t.Fatal(cerr)
		}
		if len(cfg.Encryption.Identities) != 1 || cfg.Encryption.Identities[0].Recipient().String() != a.Recipient().String() {
			t.Errorf("identities = %v", cfg.Encryption)
		}
		if !cfg.IdentityGiven {
			t.Error("IdentityGiven is false")
		}
	})

	t.Run("several identities with CRLF", func(t *testing.T) {
		value := strings.ReplaceAll(keygenFile(a)+"\n"+keygenFile(b), "\n", "\r\n")
		cfg, cerr := loadProfile(t, backupVars(map[string]string{EnvEncryptionIdentity: value}), ProfileRestore(""))
		if cerr != nil {
			t.Fatal(cerr)
		}
		if len(cfg.Encryption.Identities) != 2 {
			t.Errorf("identities = %d, want 2", len(cfg.Encryption.Identities))
		}
	})

	t.Run("malformed identity never echoed", func(t *testing.T) {
		secret := strings.Replace(a.String(), "AGE-SECRET-KEY-PQ-1", "AGE-SECRET-KEY-PQ-1X", 1)
		var logs bytes.Buffer
		_, cerr := loadProfile(t, backupVars(map[string]string{EnvEncryptionIdentity: "# comment\n" + secret, EnvLogLevel: "debug"}), ProfileRestore(""))
		wantProblem(t, cerr, EnvEncryptionIdentity, "line 2")
		logs.WriteString(cerr.Error())
		for _, part := range []string{secret, secret[16:40], a.String()[20:40]} {
			if strings.Contains(logs.String(), part) {
				t.Errorf("error contains part of the identity: %v", cerr)
			}
		}
	})

	t.Run("only comments", func(t *testing.T) {
		_, cerr := loadProfile(t, backupVars(map[string]string{EnvEncryptionIdentity: "# nothing here"}), ProfileRestore(""))
		wantProblem(t, cerr, EnvEncryptionIdentity, "no identity found")
	})

	t.Run("both forms set", func(t *testing.T) {
		path := writeFile(t, keygenFile(a))
		_, cerr := loadProfile(t, backupVars(map[string]string{EnvEncryptionIdentity: a.String(), EnvEncryptionIdentity + FileSuffix: path}), ProfileRestore(""))
		wantProblem(t, cerr, "only one of", EnvEncryptionIdentity)
	})

	t.Run("renderings hide identities", func(t *testing.T) {
		cfg, cerr := loadProfile(t, backupVars(map[string]string{
			EnvEncryptionIdentity: a.String(), EnvEncryptionRecipients: b.Recipient().String(),
			EnvHeartbeatURL: "https://hc-ping.com/" + heartbeatSecret,
		}), ProfileRestore(""))
		if cerr != nil {
			t.Fatal(cerr)
		}
		var buf bytes.Buffer
		logger := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
		logger.Debug("configuration loaded", "config", cfg, "encryption", cfg.Encryption, "heartbeat", cfg.Heartbeat)
		out := buf.String() + cfg.String() + fmt.Sprintf("%v %+v %#v %v %#v", cfg, *cfg, *cfg, cfg.Encryption, cfg.Heartbeat)
		for _, secret := range []string{a.String(), heartbeatSecret} {
			if strings.Contains(out, secret) {
				t.Errorf("output contains a secret:\n%s", out)
			}
		}
		if !strings.Contains(out, "https://hc-ping.com") || !strings.Contains(out, "recipients") {
			t.Errorf("output lacks the redacted settings:\n%s", out)
		}
	})
}

func TestAllProblemsReportedTogether(t *testing.T) {
	t.Parallel()
	_, cerr := loadProfile(t, backupVars(map[string]string{
		EnvSchedule: "61 * * * *", EnvRetentionCount: "0", EnvHeartbeatURL: "nope", EnvEncryptionRecipients: "nope",
	}), ProfileSchedule)
	if cerr == nil || len(cerr.Problems) != 4 {
		t.Fatalf("problems = %v, want 4", cerr)
	}
}
