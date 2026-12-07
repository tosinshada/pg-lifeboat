package config

import (
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

const testTargetURL = "postgres://restorer:t4rget@target.example.com:5432/postgres?sslmode=disable"

// TestRequiredSettingsDependOnTheCommand walks the "Required settings depend
// on the command" table of the configuration spec.
func TestRequiredSettingsDependOnTheCommand(t *testing.T) {
	t.Parallel()
	source := map[string]string{EnvDatabaseURL: testURL}
	bucket := map[string]string{EnvS3Bucket: "backups"}
	name := map[string]string{EnvServerName: "prod-main"}
	target := map[string]string{EnvRestoreTargetURL: testTargetURL}
	merge := func(ms ...map[string]string) map[string]string {
		out := map[string]string{}
		for _, m := range ms {
			for k, v := range m {
				out[k] = v
			}
		}
		return out
	}

	tests := []struct {
		name    string
		profile Profile
		vars    map[string]string
		// wantErr lists variables the error must name; empty means success.
		wantErr []string
		// wantSource reports whether a source connection is loaded.
		wantSource bool
	}{
		// check: source required, storage optional, name derived or given.
		{"check with source only", ProfileCheck, source, nil, true},
		{"check without source", ProfileCheck, bucket, []string{EnvDatabaseURL}, false},
		{"check with storage", ProfileCheck, merge(source, bucket), nil, true},

		// backup: source and storage required.
		{"backup with both", ProfileBackup, merge(source, bucket), nil, true},
		{"backup without a bucket", ProfileBackup, source, []string{EnvS3Bucket}, true},
		{"backup without source", ProfileBackup, merge(bucket, name), []string{EnvDatabaseURL}, false},

		// list: source not required, storage required, name required.
		{"list without connection settings", ProfileList, merge(bucket, name), nil, false},
		{"list without a server identifier", ProfileList, bucket, []string{EnvServerName}, false},
		{"list without a bucket", ProfileList, merge(source), []string{EnvS3Bucket}, true},
		{"list with source derives the name", ProfileList, merge(source, bucket), nil, true},
		{"list validates a configured source", ProfileList, merge(bucket, name, map[string]string{EnvDatabaseURL: "postgres://u@h:bad/db"}), []string{EnvDatabaseURL}, false},

		// restore with a target: source not required.
		{"restore to a target without the source", ProfileRestore(""), merge(target, bucket, name), nil, false},
		{"restore to a target without a name", ProfileRestore(""), merge(target, bucket), []string{EnvServerName}, false},
		{"restore to a flag target without the source", ProfileRestore(testTargetURL), merge(bucket, name), nil, false},
		{"restore to a target without a bucket", ProfileRestore(""), merge(target, name), []string{EnvS3Bucket}, false},

		// restore without a target: source required.
		{"restore without a target", ProfileRestore(""), merge(source, bucket), nil, true},
		{"restore without target or source", ProfileRestore(""), merge(bucket, name), []string{EnvDatabaseURL}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg, err := Load(env(tt.vars), tt.profile)
			if len(tt.wantErr) > 0 {
				if err == nil {
					t.Fatalf("expected an error naming %v, got config %v", tt.wantErr, cfg)
				}
				for _, w := range tt.wantErr {
					if !strings.Contains(err.Error(), w) {
						t.Errorf("error %q does not name %s", err, w)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if cfg.Connection.IsSet() != tt.wantSource {
				t.Errorf("source loaded = %v, want %v", cfg.Connection.IsSet(), tt.wantSource)
			}
			if cfg.ServerName == "" {
				t.Error("server name is empty")
			}
		})
	}
}

func TestUnusedSettingsAreNotRead(t *testing.T) {
	t.Parallel()
	cfg, err := Load(env(map[string]string{
		EnvServerName:       "x",
		EnvDatabaseURL:      "postgres://u@h:bad/db",
		EnvS3Endpoint:       "nonsense",
		EnvCompressionLevel: "99",
	}), Profile{Source: Unused, Storage: Unused})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Connection.IsSet() || cfg.Storage.Configured() {
		t.Errorf("unused settings loaded: %v", cfg)
	}
}

func TestStorageDefaults(t *testing.T) {
	t.Parallel()
	cfg := mustLoad(t, map[string]string{EnvDatabaseURL: testURL})
	if cfg.Storage.Region != "us-east-1" {
		t.Errorf("region = %q, want us-east-1", cfg.Storage.Region)
	}
	if cfg.Storage.ForcePathStyle {
		t.Error("path-style addressing is on by default")
	}
	if cfg.CompressionLevel != 3 {
		t.Errorf("compression level = %d, want 3", cfg.CompressionLevel)
	}
	if cfg.Storage.Configured() || cfg.Storage.Endpoint != "" || cfg.Storage.Prefix != "" {
		t.Errorf("storage = %+v, want unconfigured", cfg.Storage)
	}
}

func TestStorageSettingsAreValidated(t *testing.T) {
	t.Parallel()

	t.Run("invalid endpoint", func(t *testing.T) {
		t.Parallel()
		for _, bad := range []string{
			"minio:9000",
			"ftp://s3.example.com",
			"https://",
			"https://key:secret@s3.example.com",
			"https://s3.example.com?x=1",
			"https://s3.example.com#frag",
		} {
			err := mustFail(t, map[string]string{EnvDatabaseURL: testURL, EnvS3Endpoint: bad})
			msg := err.Error()
			if !strings.Contains(msg, EnvS3Endpoint) || !strings.Contains(msg, "http or https URL") {
				t.Errorf("%q: error %q does not name %s and the expected form", bad, msg, EnvS3Endpoint)
			}
			if strings.Contains(msg, "secret") {
				t.Errorf("%q: error %q echoes the credentials", bad, msg)
			}
		}
	})

	t.Run("valid endpoints", func(t *testing.T) {
		t.Parallel()
		for _, good := range []string{"http://seaweedfs:8333", "https://s3.eu.example.com", "https://[::1]:9000/"} {
			cfg := mustLoad(t, map[string]string{EnvDatabaseURL: testURL, EnvS3Endpoint: good})
			if cfg.Storage.Endpoint != good {
				t.Errorf("endpoint = %q, want %q", cfg.Storage.Endpoint, good)
			}
		}
	})

	t.Run("compression level out of range", func(t *testing.T) {
		t.Parallel()
		for _, bad := range []string{"40", "0", "-3", "fast", "3.5"} {
			err := mustFail(t, map[string]string{EnvDatabaseURL: testURL, EnvCompressionLevel: bad})
			if !strings.Contains(err.Error(), EnvCompressionLevel) || !strings.Contains(err.Error(), "1 to 19") {
				t.Errorf("%q: error %q does not name %s and the range", bad, err, EnvCompressionLevel)
			}
		}
		for _, good := range []string{"1", "19", " 7 "} {
			mustLoad(t, map[string]string{EnvDatabaseURL: testURL, EnvCompressionLevel: good})
		}
	})

	t.Run("prefix normalised", func(t *testing.T) {
		t.Parallel()
		for in, want := range map[string]string{"/backups/pg/": "backups/pg", "pg": "pg", "///": "", "a/b": "a/b"} {
			cfg := mustLoad(t, map[string]string{EnvDatabaseURL: testURL, EnvS3Prefix: in})
			if cfg.Storage.Prefix != want {
				t.Errorf("prefix %q -> %q, want %q", in, cfg.Storage.Prefix, want)
			}
		}
	})

	t.Run("path style", func(t *testing.T) {
		t.Parallel()
		cfg := mustLoad(t, map[string]string{EnvDatabaseURL: testURL, EnvS3ForcePathStyle: "TRUE"})
		if !cfg.Storage.ForcePathStyle {
			t.Error("path style not enabled")
		}
		err := mustFail(t, map[string]string{EnvDatabaseURL: testURL, EnvS3ForcePathStyle: "yes"})
		if !strings.Contains(err.Error(), EnvS3ForcePathStyle) {
			t.Errorf("error %q does not name %s", err, EnvS3ForcePathStyle)
		}
	})

	t.Run("all storage settings carried", func(t *testing.T) {
		t.Parallel()
		cfg := mustLoad(t, map[string]string{
			EnvDatabaseURL: testURL, EnvS3Bucket: " backups ", EnvS3Region: "eu-west-2",
			EnvS3Endpoint: "http://s3:8333", EnvS3ForcePathStyle: "true", EnvS3Prefix: "pg",
			EnvCompressionLevel: "9",
		})
		want := Storage{Bucket: "backups", Prefix: "pg", Endpoint: "http://s3:8333", Region: "eu-west-2", ForcePathStyle: true}
		if cfg.Storage != want || cfg.CompressionLevel != 9 {
			t.Errorf("storage = %+v level %d, want %+v level 9", cfg.Storage, cfg.CompressionLevel, want)
		}
	})
}

func TestRestoreTarget(t *testing.T) {
	t.Parallel()
	base := map[string]string{EnvS3Bucket: "b", EnvServerName: "prod-main"}
	with := func(extra map[string]string) map[string]string {
		out := map[string]string{}
		for k, v := range base {
			out[k] = v
		}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}

	t.Run("from variable", func(t *testing.T) {
		t.Parallel()
		cfg, err := Load(env(with(map[string]string{EnvRestoreTargetURL: testTargetURL})), ProfileRestore(""))
		if err != nil {
			t.Fatal(err)
		}
		if cfg.RestoreTarget.Host() != "target.example.com" || cfg.RestoreTarget.Password() != "t4rget" {
			t.Errorf("target = %v", cfg.RestoreTarget)
		}
	})

	t.Run("from file", func(t *testing.T) {
		t.Parallel()
		p := writeFile(t, testTargetURL+"\n")
		cfg, err := Load(env(with(map[string]string{EnvRestoreTargetURL + "_FILE": p})), ProfileRestore(""))
		if err != nil {
			t.Fatal(err)
		}
		if cfg.RestoreTarget.Host() != "target.example.com" {
			t.Errorf("target = %v", cfg.RestoreTarget)
		}
	})

	t.Run("both forms set", func(t *testing.T) {
		t.Parallel()
		p := writeFile(t, testTargetURL)
		_, err := Load(env(with(map[string]string{EnvRestoreTargetURL: testTargetURL, EnvRestoreTargetURL + "_FILE": p})), ProfileRestore(""))
		if err == nil || !strings.Contains(err.Error(), "only one of PGL_RESTORE_TARGET_URL and PGL_RESTORE_TARGET_URL_FILE may be set") {
			t.Errorf("error = %v", err)
		}
	})

	t.Run("flag over variable", func(t *testing.T) {
		t.Parallel()
		flag := "postgres://other:pw@flag.example.com/postgres"
		cfg, err := Load(env(with(map[string]string{EnvRestoreTargetURL: testTargetURL})), ProfileRestore(flag))
		if err != nil {
			t.Fatal(err)
		}
		if cfg.RestoreTarget.Host() != "flag.example.com" {
			t.Errorf("target host = %q, want flag.example.com", cfg.RestoreTarget.Host())
		}
	})

	t.Run("unparseable target not echoed", func(t *testing.T) {
		t.Parallel()
		bad := "postgres://user:hunter2@host:notaport/db"
		for _, tc := range []struct {
			profile Profile
			vars    map[string]string
			name    string
		}{
			{ProfileRestore(""), with(map[string]string{EnvRestoreTargetURL: bad}), EnvRestoreTargetURL},
			{ProfileRestore(bad), with(nil), FlagTargetURL},
		} {
			_, err := Load(env(tc.vars), tc.profile)
			if err == nil {
				t.Fatal("expected an error")
			}
			if !strings.Contains(err.Error(), tc.name) {
				t.Errorf("error %q does not name %s", err, tc.name)
			}
			for _, frag := range []string{"hunter2", "notaport", bad} {
				if strings.Contains(err.Error(), frag) {
					t.Errorf("error %q echoes %q", err, frag)
				}
			}
		}
	})

	t.Run("not read by other commands", func(t *testing.T) {
		t.Parallel()
		cfg := mustLoad(t, map[string]string{EnvDatabaseURL: testURL, EnvRestoreTargetURL: "garbage://"})
		if cfg.RestoreTarget.IsSet() {
			t.Error("restore target loaded for check")
		}
	})
}

func TestRedactionCoversBothConnectionsAndStorage(t *testing.T) {
	t.Parallel()
	cfg, err := Load(env(map[string]string{
		EnvDatabaseURL:          "postgres://backup:src-pw-marker@db.example.com/app?sslpassword=sslpw-marker",
		EnvRestoreTargetURL:     "host=target.example.com user=r password='tgt pw marker'",
		EnvS3Bucket:             "backups",
		EnvS3Endpoint:           "http://s3:8333",
		"AWS_SECRET_ACCESS_KEY": "aws-secret-marker",
	}), ProfileRestore(""))
	if err != nil {
		t.Fatal(err)
	}
	var outputs []string
	outputs = append(outputs,
		fmt.Sprintf("%v", cfg), fmt.Sprintf("%+v", cfg), fmt.Sprintf("%#v", cfg),
		fmt.Sprintf("%v", *cfg), fmt.Sprintf("%+v", *cfg), fmt.Sprintf("%#v", *cfg),
		fmt.Sprintf("%+v", cfg.RestoreTarget), fmt.Sprintf("%#v", cfg.RestoreTarget),
		cfg.Connection.ToolConnInfo("x"), cfg.RestoreTarget.ToolConnInfo("y"),
	)
	for _, format := range []string{"text", "json"} {
		var b strings.Builder
		var h slog.Handler = slog.NewTextHandler(&b, nil)
		if format == "json" {
			h = slog.NewJSONHandler(&b, nil)
		}
		slog.New(h).Info("config", "config", cfg, "deref", *cfg, "target", cfg.RestoreTarget)
		outputs = append(outputs, b.String())
	}
	for _, out := range outputs {
		for _, marker := range []string{"src-pw-marker", "tgt pw marker", "sslpw-marker", "aws-secret-marker"} {
			if strings.Contains(out, marker) {
				t.Errorf("output contains %q: %s", marker, out)
			}
		}
	}
	if !strings.Contains(outputs[0], "s3_bucket=backups") || !strings.Contains(outputs[0], "restore_target=r@target.example.com") {
		t.Errorf("String() lacks storage or target: %s", outputs[0])
	}
}
