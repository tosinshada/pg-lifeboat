package selection

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/tosinshada/pg-lifeboat/internal/pgserver"
)

func db(name string) pgserver.Database {
	return pgserver.Database{Name: name, Owner: "postgres", Encoding: "UTF8", AllowConn: true}
}

func template(name string, allowConn bool) pgserver.Database {
	d := db(name)
	d.IsTemplate = true
	d.AllowConn = allowConn
	return d
}

func noConn(name string) pgserver.Database {
	d := db(name)
	d.AllowConn = false
	return d
}

func names(dbs []pgserver.Database) []string {
	out := []string{}
	for _, d := range dbs {
		out = append(out, d.Name)
	}
	return out
}

func TestSelect(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		listing []pgserver.Database
		rules   Rules
		want    []string
		wantErr []string
	}{
		// Selecting all databases.
		{
			name:    "templates and non-connectable databases skipped",
			listing: []pgserver.Database{db("app"), db("postgres"), template("template0", false), template("template1", true), noConn("locked")},
			rules:   Rules{All: true},
			want:    []string{"app", "postgres"},
		},
		{
			name:    "managed-service databases skipped",
			listing: []pgserver.Database{db("app"), db("azure_maintenance"), db("azure_sys"), db("cloudsqladmin"), db("rdsadmin")},
			rules:   Rules{All: true},
			want:    []string{"app"},
		},
		{
			name:    "user exclusion",
			listing: []pgserver.Database{db("app"), db("postgres"), db("scratch")},
			rules:   Rules{All: true, Exclude: []string{"scratch"}},
			want:    []string{"app", "postgres"},
		},
		// Selecting named databases.
		{
			name:    "named databases exist",
			listing: []pgserver.Database{db("analytics"), db("app"), db("postgres")},
			rules:   Rules{Names: []string{"app", "analytics"}},
			want:    []string{"analytics", "app"},
		},
		{
			name:    "named database missing",
			listing: []pgserver.Database{db("app"), db("postgres")},
			rules:   Rules{Names: []string{"app", "ghost"}},
			wantErr: []string{"ghost does not exist"},
		},
		{
			name:    "case matters",
			listing: []pgserver.Database{db("App")},
			rules:   Rules{Names: []string{"app"}},
			wantErr: []string{"app does not exist"},
		},
		{
			name:    "every unavailable name reported",
			listing: []pgserver.Database{db("app"), template("template1", true), noConn("locked")},
			rules:   Rules{Names: []string{"ghost", "template1", "locked", "app"}},
			wantErr: []string{"ghost does not exist", "template1 is a template", "locked does not allow connections"},
		},
		{
			name:    "named managed-service database is selected",
			listing: []pgserver.Database{db("app"), db("rdsadmin")},
			rules:   Rules{Names: []string{"rdsadmin"}},
			want:    []string{"rdsadmin"},
		},
		{
			name:    "exclusions apply to named selection",
			listing: []pgserver.Database{db("analytics"), db("app")},
			rules:   Rules{Names: []string{"app", "analytics"}, Exclude: []string{"analytics"}},
			want:    []string{"app"},
		},
		{
			name:    "excluded names are not checked for existence",
			listing: []pgserver.Database{db("app")},
			rules:   Rules{Names: []string{"app", "ghost"}, Exclude: []string{"ghost"}},
			want:    []string{"app"},
		},
		// An empty selection is an error.
		{
			name:    "everything excluded",
			listing: []pgserver.Database{db("app"), db("postgres"), template("template0", false)},
			rules:   Rules{All: true, Exclude: []string{"app", "postgres"}},
			wantErr: []string{"no databases are selected"},
		},
		{
			name:    "every named database excluded",
			listing: []pgserver.Database{db("app")},
			rules:   Rules{Names: []string{"app"}, Exclude: []string{"app"}},
			wantErr: []string{"no databases are selected"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := Select(tt.listing, tt.rules)
			if len(tt.wantErr) > 0 {
				if err == nil {
					t.Fatalf("expected an error, got %v", names(got))
				}
				for _, w := range tt.wantErr {
					if !strings.Contains(err.Error(), w) {
						t.Errorf("error %q does not contain %q", err, w)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !reflect.DeepEqual(names(got), tt.want) {
				t.Errorf("selected %v, want %v", names(got), tt.want)
			}
		})
	}
}

func TestEmptySelectionSentinel(t *testing.T) {
	t.Parallel()
	_, err := Select(nil, Rules{All: true})
	if !errors.Is(err, ErrNothingSelected) {
		t.Errorf("error = %v, want ErrNothingSelected", err)
	}
}
