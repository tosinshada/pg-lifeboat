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

// EncryptionAge is the only encryption method written in format 1.
const EncryptionAge = "age"

// Encryption describes how a set's objects are encrypted. The zero value is
// an unencrypted set and is written as null. A value of a shape this version
// does not know is kept as decoded, so that Known reports it and it is
// written back unchanged.
type Encryption struct {
	// Method is "age" for an encrypted set this version understands, and
	// empty otherwise.
	Method string
	// Recipients are the age recipients the set was encrypted to.
	Recipients []string
	raw        json.RawMessage
}

// AgeEncryption returns the record for a set encrypted to recipients.
func AgeEncryption(recipients []string) Encryption {
	return Encryption{Method: EncryptionAge, Recipients: append([]string(nil), recipients...)}
}

// IsNone reports whether the set is unencrypted.
func (e Encryption) IsNone() bool {
	return e.Method == "" && (len(e.raw) == 0 || string(e.raw) == "null")
}

// Known reports whether this version can read the set: unencrypted, or age
// with at least one recipient.
func (e Encryption) Known() bool {
	return e.IsNone() || (e.Method == EncryptionAge && len(e.Recipients) > 0)
}

// MethodName returns the method the manifest names, including one this
// version does not know; empty when none is named.
func (e Encryption) MethodName() string {
	if e.Method != "" {
		return e.Method
	}
	var v struct {
		Method string `json:"method"`
	}
	if len(e.raw) > 0 && json.Unmarshal(e.raw, &v) == nil {
		return v.Method
	}
	return ""
}

// Describe returns "none", "age" or "unknown".
func (e Encryption) Describe() string {
	switch {
	case e.IsNone():
		return "none"
	case e.Known():
		return e.Method
	default:
		return "unknown"
	}
}

type encryptionJSON struct {
	Method     string   `json:"method"`
	Recipients []string `json:"recipients"`
}

// MarshalJSON writes null when unencrypted.
func (e Encryption) MarshalJSON() ([]byte, error) {
	switch {
	case e.Method != "":
		return json.Marshal(encryptionJSON{Method: e.Method, Recipients: e.Recipients})
	case e.IsNone():
		return []byte("null"), nil
	default:
		return e.raw, nil
	}
}

// UnmarshalJSON accepts null, the age form, and keeps any other value raw.
func (e *Encryption) UnmarshalJSON(b []byte) error {
	*e = Encryption{}
	if string(b) == "null" {
		return nil
	}
	e.raw = append(json.RawMessage(nil), b...)
	var v encryptionJSON
	if err := json.Unmarshal(b, &v); err != nil {
		return nil //nolint:nilerr // an unknown shape is reported through Known
	}
	if v.Method != EncryptionAge || len(v.Recipients) == 0 {
		return nil
	}
	for _, r := range v.Recipients {
		if r == "" {
			return nil
		}
	}
	e.Method, e.Recipients = v.Method, v.Recipients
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
