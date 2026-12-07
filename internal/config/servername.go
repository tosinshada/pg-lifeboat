package config

import (
	"regexp"
	"strings"
)

// serverNameMaxLen is the longest accepted server identifier.
const serverNameMaxLen = 63

var validServerName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,63}$`)

// ValidServerName reports whether name may be used as a server identifier:
// letters, digits, '.', '_' and '-', 1 to 63 characters, not "." or "..".
func ValidServerName(name string) bool {
	return validServerName.MatchString(name) && name != "." && name != ".."
}

// resolveServerName returns PGL_SERVER_NAME when set and valid, otherwise a
// name derived from the connection's single TCP host.
// nameRequired reports a missing name when there is no connection to derive
// it from.
func resolveServerName(l *loader, value string, explicit bool, conn Connection, connOK, nameRequired bool) string {
	if explicit {
		if !ValidServerName(value) {
			l.problem("%s: %q is invalid; use 1 to 63 letters, digits, '.', '_' or '-' (not \".\" or \"..\")", EnvServerName, value)
			return ""
		}
		return value
	}
	if !connOK {
		if nameRequired {
			l.problem("%s is required when no connection settings are configured", EnvServerName)
		}
		return ""
	}
	hosts := conn.hosts()
	if len(hosts) > 1 {
		l.problem("%s is required when the connection lists several hosts", EnvServerName)
		return ""
	}
	if isSocketPath(hosts[0]) {
		l.problem("%s is required when connecting through a Unix socket", EnvServerName)
		return ""
	}
	name := DeriveServerName(hosts[0])
	if !ValidServerName(name) {
		l.problem("%s is required: no usable name can be derived from host %q", EnvServerName, hosts[0])
		return ""
	}
	return name
}

// DeriveServerName replaces every character outside the allowed set with '-'
// and truncates to the maximum length.
func DeriveServerName(host string) string {
	var b strings.Builder
	for _, r := range host {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	name := b.String()
	if len(name) > serverNameMaxLen {
		name = name[:serverNameMaxLen]
	}
	return name
}
