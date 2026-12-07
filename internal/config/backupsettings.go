package config

import (
	"fmt"
	"log/slog"
	"net/url"
	"strconv"
	"strings"
	"time"

	"filippo.io/age"

	"github.com/tosinshada/pg-lifeboat/internal/cron"
)

// Retention holds the PGL_RETENTION_* rules; a zero field is an unset rule.
type Retention struct {
	Count, Days, Daily, Weekly, Monthly int
}

// Configured reports whether at least one rule is set.
func (r Retention) Configured() bool {
	return r.Count > 0 || r.Days > 0 || r.Daily > 0 || r.Weekly > 0 || r.Monthly > 0
}

// String lists the set rules, for example "count 7, daily 7", or "off".
func (r Retention) String() string {
	var parts []string
	for _, p := range []struct {
		name string
		n    int
	}{{"count", r.Count}, {"days", r.Days}, {"daily", r.Daily}, {"weekly", r.Weekly}, {"monthly", r.Monthly}} {
		if p.n > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", p.name, p.n))
		}
	}
	if len(parts) == 0 {
		return "off"
	}
	return strings.Join(parts, ", ")
}

// MaxRetention bounds each PGL_RETENTION_* value.
const MaxRetention = 100000

// SecretURL is a URL whose path, query and user information are secret. It
// renders as scheme and host only.
type SecretURL struct {
	u *url.URL
}

// IsSet reports whether a URL is held.
func (s SecretURL) IsSet() bool { return s.u != nil }

// URL returns a copy of the full URL.
func (s SecretURL) URL() *url.URL {
	if s.u == nil {
		return nil
	}
	c := *s.u
	return &c
}

// String returns scheme://host, or "" when unset.
func (s SecretURL) String() string {
	if s.u == nil {
		return ""
	}
	return s.u.Scheme + "://" + s.u.Host
}

// GoString keeps %#v from printing the secret parts.
func (s SecretURL) GoString() string { return "config.SecretURL{" + s.String() + "}" }

// LogValue renders the URL for slog without its secret parts.
func (s SecretURL) LogValue() slog.Value { return slog.StringValue(s.String()) }

// Encryption holds the age recipients that backups encrypt to and the
// identities that restore decrypts with. Its renderings never include an
// identity.
type Encryption struct {
	Recipients []*age.HybridRecipient
	Identities []*age.HybridIdentity
}

// Enabled reports whether backups are encrypted.
func (e Encryption) Enabled() bool { return len(e.Recipients) > 0 }

// HasIdentity reports whether an identity is configured.
func (e Encryption) HasIdentity() bool { return len(e.Identities) > 0 }

// RecipientStrings returns the recipients in their age1… form.
func (e Encryption) RecipientStrings() []string {
	out := make([]string, len(e.Recipients))
	for i, r := range e.Recipients {
		out[i] = r.String()
	}
	return out
}

// String summarises the settings without secrets.
func (e Encryption) String() string {
	return fmt.Sprintf("recipients=%d identity=%t", len(e.Recipients), e.HasIdentity())
}

// GoString keeps %#v from printing identities.
func (e Encryption) GoString() string { return "config.Encryption{" + e.String() + "}" }

// LogValue renders the settings for slog without identities.
func (e Encryption) LogValue() slog.Value {
	return slog.GroupValue(slog.Int("recipients", len(e.Recipients)), slog.Bool("identity", e.HasIdentity()))
}

// parseSchedule parses PGL_SCHEDULE in the time zone named by TZ.
func parseSchedule(l *loader, value string, explicit bool, req Requirement) *cron.Schedule {
	if !explicit {
		if req == Required {
			l.problem("%s is required by the schedule command; to take a single backup, run the backup command instead", EnvSchedule)
		}
		return nil
	}
	tz, _ := l.lookup(EnvTZ)
	tz = strings.TrimPrefix(strings.TrimSpace(tz), ":")
	loc := time.UTC
	if tz != "" {
		var err error
		if loc, err = time.LoadLocation(tz); err != nil {
			l.problem("%s: %q is not a known time zone (examples: UTC, Europe/Berlin, America/New_York)", EnvTZ, tz)
			return nil
		}
	}
	s, err := cron.Parse(value, loc)
	if err != nil {
		l.problem("%s: %v", EnvSchedule, err)
		return nil
	}
	return s
}

// parseRetention reads the PGL_RETENTION_* rules.
func parseRetention(l *loader, values map[string]string, explicit map[string]bool, req Requirement) Retention {
	var r Retention
	for _, rule := range []struct {
		name string
		dst  *int
	}{
		{EnvRetentionCount, &r.Count}, {EnvRetentionDays, &r.Days}, {EnvRetentionDaily, &r.Daily},
		{EnvRetentionWeekly, &r.Weekly}, {EnvRetentionMonthly, &r.Monthly},
	} {
		if !explicit[rule.name] {
			continue
		}
		n, err := strconv.Atoi(strings.TrimSpace(values[rule.name]))
		if err != nil || n < 1 || n > MaxRetention {
			l.problem("%s: %q must be an integer from 1 to %d", rule.name, values[rule.name], MaxRetention)
			continue
		}
		*rule.dst = n
	}
	if req == Required && !r.Configured() && !anyExplicit(explicit, retentionVariables...) {
		l.problem("no retention rule is configured: set at least one of %s", strings.Join(retentionVariables, ", "))
	}
	return r
}

var retentionVariables = []string{EnvRetentionCount, EnvRetentionDays, EnvRetentionDaily, EnvRetentionWeekly, EnvRetentionMonthly}

func anyExplicit(explicit map[string]bool, names ...string) bool {
	for _, n := range names {
		if explicit[n] {
			return true
		}
	}
	return false
}

// parseHeartbeat validates PGL_HEARTBEAT_URL without ever echoing it.
func parseHeartbeat(l *loader, value string, explicit bool) SecretURL {
	if !explicit {
		return SecretURL{}
	}
	u, err := url.Parse(strings.TrimSpace(value))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Hostname() == "" || u.Opaque != "" {
		l.problem("%s: must be an http or https URL with a host (example: https://hc-ping.com/<uuid>)", EnvHeartbeatURL)
		return SecretURL{}
	}
	u.Fragment, u.RawFragment = "", ""
	return SecretURL{u: u}
}

// parseRecipients reads PGL_ENCRYPTION_RECIPIENTS: age post-quantum hybrid
// recipients, comma-separated, duplicates removed.
func parseRecipients(l *loader, value string) []*age.HybridRecipient {
	var out []*age.HybridRecipient
	for i, entry := range ParseList(value) {
		r, err := age.ParseHybridRecipient(entry)
		switch {
		case err == nil:
		case strings.HasPrefix(entry, "age1") && !strings.HasPrefix(entry, "age1pq1"):
			l.problem("%s: entry %d is a classic X25519 recipient; only post-quantum recipients (age1pq1…) are accepted, "+
				"as generated by age-keygen from age 1.3 on", EnvEncryptionRecipients, i+1)
			continue
		default:
			l.problem("%s: entry %d is not an age post-quantum recipient (expected age1pq1…; SSH and plugin recipients are not supported)", EnvEncryptionRecipients, i+1)
			continue
		}
		out = append(out, r)
	}
	if strings.TrimSpace(value) != "" && len(out) == 0 && len(ParseList(value)) == 0 {
		l.problem("%s: no recipient given", EnvEncryptionRecipients)
	}
	return out
}

// parseIdentities reads PGL_ENCRYPTION_IDENTITY in the age identity file
// format. Problems name line numbers only, never content.
func parseIdentities(l *loader, value string, explicit bool) []*age.HybridIdentity {
	if !explicit {
		return nil
	}
	var out []*age.HybridIdentity
	bad := false
	for i, line := range strings.Split(value, "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		id, err := age.ParseHybridIdentity(line)
		switch {
		case err == nil:
		case strings.HasPrefix(strings.ToUpper(line), "AGE-SECRET-KEY-1"):
			l.problem("%s: line %d is a classic X25519 identity; only post-quantum identities (AGE-SECRET-KEY-PQ-1…) are accepted", EnvEncryptionIdentity, i+1)
			bad = true
			continue
		default:
			l.problem("%s: line %d is not an age post-quantum identity (expected AGE-SECRET-KEY-PQ-1…; plugin and SSH identities are not supported)", EnvEncryptionIdentity, i+1)
			bad = true
			continue
		}
		out = append(out, id)
	}
	if len(out) == 0 && !bad {
		l.problem("%s: no identity found", EnvEncryptionIdentity)
	}
	return out
}
