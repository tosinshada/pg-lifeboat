//go:build integration

package cli

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/tosinshada/pg-lifeboat/internal/config"
	"github.com/tosinshada/pg-lifeboat/internal/testpg"
)

func TestCheckEndToEnd(t *testing.T) {
	const marker = "pw-marker-7f3a9c"
	srv := testpg.Start(t, marker)
	root := fakeToolTree(t, srv.Major)

	r := run(context.Background(), t, map[string]string{
		config.EnvDatabaseURL:  srv.URL,
		config.EnvPGClientRoot: root,
		config.EnvLogLevel:     "debug",
		config.EnvServerName:   "integration",
	}, nil, "check")

	if r.code != ExitOK {
		t.Fatalf("exit code = %d\nstdout:\n%s\nstderr:\n%s", r.code, r.stdout, r.stderr)
	}
	major := strconv.Itoa(srv.Major)
	wantLines := []*regexp.Regexp{
		regexp.MustCompile(`(?m)^Server:\s+integration$`),
		regexp.MustCompile(`(?m)^Connection:\s+postgres@` + regexp.QuoteMeta(srv.Host) + `:` + strconv.Itoa(srv.Port) + `/postgres\?sslmode=disable$`),
		regexp.MustCompile(`(?m)^Server version:\s+` + major + `\S* \(major ` + major + `\)$`),
		regexp.MustCompile(`(?m)^Client tools:\s+PostgreSQL ` + major + ` in `),
		regexp.MustCompile(`(?m)^Databases selected \(4\):$`),
		regexp.MustCompile(`(?m)^\s+App\s+postgres\s+UTF8`),
		regexp.MustCompile(`(?m)^\s+app\s+app_owner\s+UTF8\s+en_US\.utf8\s+en_US\.utf8$`),
		regexp.MustCompile(`(?m)^\s+legacy\s+legacy_owner\s+LATIN1\s+C\s+C$`),
		regexp.MustCompile(`(?m)^\s+postgres\s+postgres\s+UTF8`),
	}
	for _, re := range wantLines {
		if !re.MatchString(r.stdout) {
			t.Errorf("report does not match %s:\n%s", re, r.stdout)
		}
	}
	for _, skipped := range []string{"template0", "template1", "locked"} {
		if strings.Contains(r.stdout, skipped) {
			t.Errorf("report lists %s", skipped)
		}
	}
	if strings.Contains(r.stdout, "level=") {
		t.Error("stdout contains log lines")
	}
	if !strings.Contains(r.stderr, "level=DEBUG") {
		t.Errorf("stderr has no debug lines: %q", r.stderr)
	}
	if strings.Contains(r.stdout, marker) || strings.Contains(r.stderr, marker) {
		t.Errorf("password marker found in output\nstdout:\n%s\nstderr:\n%s", r.stdout, r.stderr)
	}
}
