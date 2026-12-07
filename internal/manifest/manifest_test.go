package manifest

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

func sample() *Manifest {
	yes := true
	start := time.Date(2026, 12, 7, 2, 0, 0, 0, time.UTC)
	return &Manifest{
		FormatVersion: FormatVersion,
		SetID:         "2026-12-07T020000Z",
		Status:        StatusPartial,
		StartedAt:     start,
		FinishedAt:    start.Add(7 * time.Minute),
		Server:        Server{Name: "prod-main", Version: "17.12", VersionNum: 170012},
		Tool:          Tool{Version: "0.1.0", PgDumpVersion: "17.12"},
		Compression:   Compression,
		Globals:       Globals{Status: EntryOK, Key: "globals.sql.zst", Bytes: 4211, SHA256: "aa", RolePasswords: &yes},
		Databases: []Database{
			{Name: "app", Status: EntryOK, Key: "databases/app.dump.zst", Bytes: 1837, SHA256: "bb", DurationSeconds: 41.5,
				Owner: "app", Encoding: "UTF8", Collate: "en_US.UTF-8", CType: "en_US.UTF-8", LocaleProvider: "libc"},
			{Name: "broken", Status: EntryFailed, Error: "pg_dump exited with status 1: boom",
				Owner: "o", Encoding: "UTF8", Collate: "C", CType: "C", LocaleProvider: "icu", Locale: "en-US", ICURules: "&a<b"},
		},
	}
}

func TestRoundTrip(t *testing.T) {
	t.Parallel()
	m := sample()
	data, err := Encode(m)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Decode(m.SetID, data)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, m) {
		t.Errorf("round trip:\n got %+v\nwant %+v", got, m)
	}
	s := string(data)
	for _, want := range []string{`"format_version": 1`, `"encryption": null`, `"compression": "zstd"`, `"role_passwords": true`, `"version_num": 170012`} {
		if !strings.Contains(s, want) {
			t.Errorf("encoded manifest lacks %s:\n%s", want, s)
		}
	}
}

func TestFailedEntryHasNoKey(t *testing.T) {
	t.Parallel()
	data, err := Encode(&Manifest{Databases: []Database{{Name: "broken", Status: EntryFailed, Error: "x"}}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"key"`) || strings.Contains(string(data), `"sha256"`) {
		t.Errorf("failed entry carries a key or hash:\n%s", data)
	}
	if !strings.Contains(string(data), `"error": "x"`) {
		t.Errorf("failed entry lacks its error:\n%s", data)
	}
}

func TestSetStatus(t *testing.T) {
	t.Parallel()
	ok := Database{Status: EntryOK, Key: "k"}
	bad := Database{Status: EntryFailed}
	tests := []struct {
		name    string
		globals bool
		dbs     []Database
		want    string
	}{
		{"everything stored", true, []Database{ok, ok, ok}, StatusComplete},
		{"one database failed", true, []Database{ok, bad, ok}, StatusPartial},
		{"only the roles file failed", false, []Database{ok, ok, ok}, StatusPartial},
		{"nothing stored", true, []Database{bad, bad, bad}, StatusFailed},
		{"nothing stored, roles failed", false, []Database{bad}, StatusFailed},
	}
	for _, tt := range tests {
		if got := SetStatus(tt.globals, tt.dbs); got != tt.want {
			t.Errorf("%s: status = %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestNewerFormatRejected(t *testing.T) {
	t.Parallel()
	_, err := Decode("2026-12-07T020000Z", []byte(`{"format_version": 2, "set_id": "x"}`))
	var fe *FormatError
	if !errors.As(err, &fe) {
		t.Fatalf("error = %v, want *FormatError", err)
	}
	want := "backup set 2026-12-07T020000Z: manifest format_version 2 is newer than the supported version 1; use a newer pg-lifeboat"
	if err.Error() != want {
		t.Errorf("error = %q\nwant %q", err, want)
	}
}

func TestUnknownFieldsTolerated(t *testing.T) {
	t.Parallel()
	m, err := Decode("s", []byte(`{"format_version": 1, "status": "complete", "future": {"x": 1},
		"encryption": {"scheme": "age"}, "databases": [{"name": "a", "status": "ok", "key": "k", "extra": true}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if m.Status != StatusComplete || len(m.Databases) != 1 || !m.Databases[0].Stored() {
		t.Errorf("decoded %+v", m)
	}
	if m.Encryption.IsNone() {
		t.Error("encryption block lost")
	}
}

func TestUnreadable(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{`not json`, `{}`, `{"format_version": 0}`, `{"format_version": 1, "databases": 5}`} {
		_, err := Decode("s", []byte(bad))
		if !errors.Is(err, ErrUnreadable) {
			t.Errorf("%s: error = %v, want unreadable", bad, err)
		}
	}
}
