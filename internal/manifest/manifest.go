// Package manifest defines manifest.json, the document written last into a
// backup set that records what the set contains and marks it as usable.
package manifest

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// FormatVersion is the manifest format this code writes and understands.
const FormatVersion = 1

// Set statuses.
const (
	StatusComplete = "complete"
	StatusPartial  = "partial"
	StatusFailed   = "failed"
)

// Entry statuses for the roles file and databases.
const (
	EntryOK     = "ok"
	EntryFailed = "failed"
)

// Compression is the only compression written in format 1.
const Compression = "zstd"

// Manifest is the content of manifest.json.
type Manifest struct {
	FormatVersion int        `json:"format_version"`
	SetID         string     `json:"set_id"`
	Status        string     `json:"status"`
	StartedAt     time.Time  `json:"started_at"`
	FinishedAt    time.Time  `json:"finished_at"`
	Server        Server     `json:"server"`
	Tool          Tool       `json:"tool"`
	Compression   string     `json:"compression"`
	Encryption    Encryption `json:"encryption"`
	Globals       Globals    `json:"globals"`
	Databases     []Database `json:"databases"`
}

// Server describes the server the set was taken from.
type Server struct {
	Name       string `json:"name"`
	Version    string `json:"version"`
	VersionNum int    `json:"version_num"`
}

// Major returns the server's major version.
func (s Server) Major() int { return s.VersionNum / 10000 }

// Tool records the software that wrote the set.
type Tool struct {
	Version       string `json:"version"`
	PgDumpVersion string `json:"pg_dump_version"`
}

// Encryption is null in this format; a later change fills it in. It keeps
// whatever JSON it was decoded from.
type Encryption struct {
	raw json.RawMessage
}

// IsNone reports whether the set is unencrypted.
func (e Encryption) IsNone() bool {
	return len(e.raw) == 0 || string(e.raw) == "null"
}

// MarshalJSON writes null when no encryption is recorded.
func (e Encryption) MarshalJSON() ([]byte, error) {
	if e.IsNone() {
		return []byte("null"), nil
	}
	return e.raw, nil
}

// UnmarshalJSON keeps the raw value; null decodes to no encryption.
func (e *Encryption) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		e.raw = nil
		return nil
	}
	e.raw = append(json.RawMessage(nil), b...)
	return nil
}

// Globals describes the roles and tablespaces file.
type Globals struct {
	Status string `json:"status"`
	Key    string `json:"key,omitempty"`
	Bytes  int64  `json:"bytes,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
	// RolePasswords is set when the file is stored.
	RolePasswords *bool  `json:"role_passwords,omitempty"`
	Error         string `json:"error,omitempty"`
}

// Stored reports whether the roles file is in the set.
func (g Globals) Stored() bool { return g.Status == EntryOK && g.Key != "" }

// Database describes one selected database.
type Database struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	// Key, Bytes, SHA256 and DurationSeconds are set for stored databases.
	Key             string  `json:"key,omitempty"`
	Bytes           int64   `json:"bytes,omitempty"`
	SHA256          string  `json:"sha256,omitempty"`
	DurationSeconds float64 `json:"duration_seconds,omitempty"`
	// Error is set for failed databases.
	Error          string `json:"error,omitempty"`
	Owner          string `json:"owner"`
	Encoding       string `json:"encoding"`
	Collate        string `json:"collate"`
	CType          string `json:"ctype"`
	LocaleProvider string `json:"locale_provider"`
	Locale         string `json:"locale"`
	ICURules       string `json:"icu_rules"`
}

// Stored reports whether the database's dump is in the set.
func (d Database) Stored() bool { return d.Status == EntryOK && d.Key != "" }

// SetStatus derives the set status: complete when the roles file and every
// database were stored, failed when no database was stored, partial
// otherwise.
func SetStatus(globalsStored bool, dbs []Database) string {
	stored := 0
	for _, d := range dbs {
		if d.Stored() {
			stored++
		}
	}
	switch {
	case stored == 0:
		return StatusFailed
	case stored == len(dbs) && globalsStored:
		return StatusComplete
	default:
		return StatusPartial
	}
}

// StoredCount returns the number of databases stored.
func (m *Manifest) StoredCount() int {
	n := 0
	for _, d := range m.Databases {
		if d.Stored() {
			n++
		}
	}
	return n
}

// TotalBytes returns the stored size of the set's objects.
func (m *Manifest) TotalBytes() int64 {
	total := m.Globals.Bytes
	for _, d := range m.Databases {
		total += d.Bytes
	}
	return total
}

// Encode renders the manifest as indented JSON.
func Encode(m *Manifest) ([]byte, error) {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// FormatError reports a manifest written in a newer format.
type FormatError struct {
	SetID     string
	Found     int
	Supported int
}

func (e *FormatError) Error() string {
	return fmt.Sprintf("backup set %s: manifest format_version %d is newer than the supported version %d; use a newer pg-lifeboat",
		e.SetID, e.Found, e.Supported)
}

// ErrUnreadable is wrapped by errors for manifests that cannot be parsed.
var ErrUnreadable = errors.New("manifest is unreadable")

// Decode parses a manifest of set setID. It rejects newer formats with a
// *FormatError and ignores unknown fields.
func Decode(setID string, data []byte) (*Manifest, error) {
	var probe struct {
		FormatVersion *int `json:"format_version"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return nil, fmt.Errorf("backup set %s: %w: %v", setID, ErrUnreadable, err)
	}
	switch {
	case probe.FormatVersion == nil || *probe.FormatVersion < 1:
		return nil, fmt.Errorf("backup set %s: %w: no valid format_version", setID, ErrUnreadable)
	case *probe.FormatVersion > FormatVersion:
		return nil, &FormatError{SetID: setID, Found: *probe.FormatVersion, Supported: FormatVersion}
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("backup set %s: %w: %v", setID, ErrUnreadable, err)
	}
	return &m, nil
}
