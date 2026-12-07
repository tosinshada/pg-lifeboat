package cli

import (
	"context"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tosinshada/pg-lifeboat/internal/manifest"
	"github.com/tosinshada/pg-lifeboat/internal/pgtool"
	"github.com/tosinshada/pg-lifeboat/internal/restore"
)

func TestRestoreGlobalsModes(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		args      []string
		roles     string
		psqlInput []string // statements psql must receive
		skipped   []string // statements psql must not receive
	}{
		{[]string{"--globals"}, "Roles file:  applied (missing only): 1 created, 2 unchanged",
			[]string{"CREATE ROLE newbie;"}, []string{"CREATE ROLE o;", "restorer"}},
		{[]string{"--globals=missing"}, "Roles file:  applied (missing only): 1 created, 2 unchanged",
			[]string{"CREATE ROLE newbie;"}, []string{"CREATE ROLE o;", "restorer"}},
		{[]string{"--globals=replace"}, "Roles file:  applied (replace): 1 created, 1 replaced, 1 unchanged",
			[]string{"CREATE ROLE newbie;", "CREATE ROLE o;"}, []string{"restorer"}},
		{nil, "Roles file:  not requested (use --globals to apply it)", nil, nil},
	} {
		t.Run(strings.Join(tt.args, " "), func(t *testing.T) {
			t.Parallel()
			h, _ := restoreHarness(t)
			var mu sync.Mutex
			var psql []string
			h.tools = func(_ context.Context, c pgtool.Command) error {
				input, err := io.ReadAll(c.Stdin)
				if strings.TrimSuffix(filepath.Base(c.Path), ".exe") == "psql" {
					mu.Lock()
					psql = append(psql, string(input))
					mu.Unlock()
				}
				return err
			}
			r := h.run(context.Background(), append([]string{"restore"}, tt.args...)...)
			if r.code != ExitOK || !strings.Contains(r.stdout, tt.roles) {
				t.Fatalf("exit %d, stdout:\n%s\nstderr: %s", r.code, r.stdout, r.stderr)
			}
			if tt.args == nil {
				if len(psql) != 0 {
					t.Errorf("psql ran without --globals")
				}
				return
			}
			if len(psql) != 1 {
				t.Fatalf("psql ran %d times", len(psql))
			}
			for _, s := range tt.psqlInput {
				if !strings.Contains(psql[0], s) {
					t.Errorf("psql input lacks %q:\n%s", s, psql[0])
				}
			}
			for _, s := range tt.skipped {
				if strings.Contains(psql[0], s) {
					t.Errorf("psql input has %q:\n%s", s, psql[0])
				}
			}
		})
	}
}

func TestRestoreSummaryRoles(t *testing.T) {
	t.Parallel()
	m := &manifest.Manifest{SetID: "2026-12-07T020000Z", Status: manifest.StatusComplete, Server: manifest.Server{Version: "17.12"}}
	item := restore.Item{Source: manifest.Database{Name: "app"}, Target: "app"}
	result := func(roles restore.RolesOutcome) *restore.Result {
		return &restore.Result{
			Plan:      &restore.Plan{Manifest: m},
			Target:    "restorer@db.example.com:5432/postgres",
			Roles:     roles,
			Databases: []restore.DatabaseResult{{Item: item, Status: restore.DBRestored, Duration: 1500 * time.Millisecond}},
		}
	}
	databases := "\nDatabases (1 of 1 restored):\n" +
		"  SOURCE  TARGET  RESULT    DURATION\n" +
		"  app     app     restored  1.5s\n"
	head := "Backup set:  2026-12-07T020000Z (complete, server prod, PostgreSQL 17.12)\n" +
		"Target:      restorer@db.example.com:5432/postgres\n"
	for _, tt := range []struct {
		name  string
		roles restore.RolesOutcome
		want  string
	}{
		{"no globals", restore.RolesOutcome{},
			head + "Roles file:  not requested (use --globals to apply it)\n" + databases},
		{"missing mode", restore.RolesOutcome{Requested: true, Mode: restore.GlobalsMissing,
			Created: []string{"app_owner", "reader"}, Unchanged: []string{"plain", "postgres"}},
			head + "Roles file:  applied (missing only): 2 created, 2 unchanged\n" +
				"  Created:         app_owner, reader\n" +
				"  Left unchanged:  plain, postgres\n" + databases},
		{"replace mode", restore.RolesOutcome{Requested: true, Mode: restore.GlobalsReplace, Duplicates: 1,
			Created: []string{"reader"}, Replaced: []string{"app_owner", "plain"}, Unchanged: []string{"postgres"}},
			head + "Roles file:  applied (replace): 1 created, 2 replaced, 1 unchanged, 1 object already existed\n" +
				"  Created:         reader\n" +
				"  Left unchanged:  postgres\n" + databases},
		{"missing mode, nothing to create", restore.RolesOutcome{Requested: true, Mode: restore.GlobalsMissing,
			Unchanged: []string{"postgres"}},
			head + "Roles file:  applied (missing only): 0 created, 1 unchanged\n" +
				"  Left unchanged:  postgres\n" + databases},
		{"failed statements", restore.RolesOutcome{Requested: true, Mode: restore.GlobalsMissing,
			Created: []string{"reader"}, Unchanged: []string{"postgres"}, Errors: []restore.StatementError{{SQLState: "42501"}, {SQLState: "42501"}}},
			head + "Roles file:  applied (missing only) with 2 failed statements (see the log): 1 created, 1 unchanged\n" +
				"  Left unchanged:  postgres\n" + databases},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var b strings.Builder
			if err := writeRestoreSummary(&b, "prod", result(tt.roles)); err != nil {
				t.Fatal(err)
			}
			if b.String() != tt.want {
				t.Errorf("summary:\n%s\nwant:\n%s", b.String(), tt.want)
			}
		})
	}
}
