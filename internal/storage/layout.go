package storage

import (
	"strings"
	"time"
)

// Object names inside a set.
const (
	ManifestName    = "manifest.json"
	GlobalsName     = "globals.sql.zst"
	DatabasesDir    = "databases/"
	DumpSuffix      = ".dump.zst"
	setIDTimeLayout = "2006-01-02T150405Z"
)

// Layout places a server's sets in the bucket:
// <prefix>/<server>/<set-id>/<object>, with no leading separator when the
// prefix is empty.
type Layout struct {
	Prefix string
	Server string
}

// ServerPath is the key prefix holding all sets of the server, ending in '/'.
func (l Layout) ServerPath() string {
	if l.Prefix == "" {
		return l.Server + "/"
	}
	return l.Prefix + "/" + l.Server + "/"
}

// SetPath is the key prefix of one set, ending in '/'.
func (l Layout) SetPath(setID string) string {
	return l.ServerPath() + setID + "/"
}

// Key returns the full key of an object inside a set, given its key relative
// to the set (as the manifest records it).
func (l Layout) Key(setID, rel string) string {
	return l.SetPath(setID) + rel
}

// SetID returns the set identifier for a run starting at t: its UTC time to
// the second.
func SetID(t time.Time) string {
	return t.UTC().Format(setIDTimeLayout)
}

// ValidSetID reports whether s has the form of a set identifier.
func ValidSetID(s string) bool {
	_, err := time.Parse(setIDTimeLayout, s)
	return err == nil
}

// DatabaseKey returns the key, relative to the set, of a database's dump.
func DatabaseKey(name string) string {
	return DatabasesDir + EncodeName(name) + DumpSuffix
}

// EncodeName maps a database name to a key segment: ASCII letters, digits,
// '.', '_' and '-' are kept and every other byte becomes %XX. The mapping is
// injective because '%' itself is always encoded.
func EncodeName(name string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '.', c == '_', c == '-':
			b.WriteByte(c)
		default:
			b.WriteByte('%')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&0xF])
		}
	}
	return b.String()
}
