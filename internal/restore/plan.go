// Package restore plans and runs restores from a stored backup set.
package restore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"filippo.io/age"

	"github.com/tosinshada/pg-lifeboat/internal/manifest"
	"github.com/tosinshada/pg-lifeboat/internal/pgclient"
	"github.com/tosinshada/pg-lifeboat/internal/pgserver"
	"github.com/tosinshada/pg-lifeboat/internal/storage"
	"github.com/tosinshada/pg-lifeboat/internal/stream"
)

// Latest names the latest complete set.
const Latest = "latest"

// ChooseSet finds the set to restore: the newest complete set when want is
// empty or "latest", otherwise the set named want, which must be complete or
// partial.
func ChooseSet(ctx context.Context, st storage.Store, l storage.Layout, want string) (storage.Set, error) {
	ids, err := storage.SetIDs(ctx, st, l)
	if err != nil {
		return storage.Set{}, err
	}
	where := "s3://" + st.Bucket() + "/" + l.ServerPath()
	if want == "" || want == Latest {
		for _, id := range ids {
			set, err := storage.ReadSet(ctx, st, l, id)
			if err != nil {
				return storage.Set{}, err
			}
			if set.Status == manifest.StatusComplete && set.Manifest != nil {
				return set, nil
			}
		}
		return storage.Set{}, fmt.Errorf("no complete backup set exists for server %s in %s; "+
			"run \"pg-lifeboat list\" to see the stored sets and name one with --set <set-id>", l.Server, where)
	}
	if !slices.Contains(ids, want) {
		return storage.Set{}, fmt.Errorf("backup set %s does not exist for server %s in %s", want, l.Server, where)
	}
	set, err := storage.ReadSet(ctx, st, l, want)
	if err != nil {
		return storage.Set{}, err
	}
	switch {
	case set.Status == storage.StatusUnreadable:
		return storage.Set{}, set.Err
	case !set.Restorable():
		return storage.Set{}, fmt.Errorf("backup set %s is %s and cannot be restored", want, set.Status)
	}
	return set, nil
}

// Rename restores database Old as New.
type Rename struct {
	Old, New string
}

// ParseRename parses an "old:new" pair.
func ParseRename(s string) (Rename, error) {
	from, to, ok := strings.Cut(s, ":")
	if !ok || from == "" || to == "" || strings.Contains(to, ":") {
		return Rename{}, fmt.Errorf("invalid rename %q: use the form old:new, for example app:app_restored", s)
	}
	return Rename{Old: from, New: to}, nil
}

// Options are the restore flags.
type Options struct {
	// Databases are the databases to restore; empty means every stored one.
	Databases []string
	Renames   []Rename
	Globals   GlobalsMode
	Clean     bool
	NoOwner   bool
	NoACL     bool
	// Identities are the age identities for an encrypted set; ignored for an
	// unencrypted one.
	Identities []*age.HybridIdentity
}

// TargetDatabase is an existing database on the target.
type TargetDatabase struct {
	Name  string
	Empty bool
}

// Target is a snapshot of the target server.
type Target struct {
	Version pgserver.Version
	// Databases are the existing databases by name.
	Databases map[string]TargetDatabase
	Roles     []string
	// ConnDatabase is the database the target connection uses.
	ConnDatabase string
	// SessionUser is the role the target connection logged in as.
	SessionUser string
}

// RolesInput is the roles file as read during planning: the parsed file, or
// why it could not be read, verified or parsed.
type RolesInput struct {
	File *RolesFile
	Err  error
}

// Mode is how a database is created on the target.
type Mode int

// Creation modes (design D12).
const (
	// FromArchive: pg_restore --create, connected to the target
	// connection's database.
	FromArchive Mode = iota
	// FromManifest: CREATE DATABASE from manifest metadata, then pg_restore
	// into it.
	FromManifest
	// IntoExisting: pg_restore into the existing, empty database.
	IntoExisting
)

func (m Mode) String() string {
	switch m {
	case FromArchive:
		return "from archive"
	case FromManifest:
		return "from manifest"
	default:
		return "into existing"
	}
}

// Item is one database to restore.
type Item struct {
	Source manifest.Database
	Target string
	Mode   Mode
	// Drop is set when the existing target database is dropped first.
	Drop bool
}

// Renamed reports whether the database is restored under a new name.
func (i Item) Renamed() bool { return i.Target != i.Source.Name }

// Plan is a restore that passed every check.
type Plan struct {
	Manifest *manifest.Manifest
	Globals  GlobalsMode
	// Roles is the filtered roles file; set when Globals is requested.
	Roles   *RolesSelection
	NoOwner bool
	NoACL   bool
	// Stage reads the set's stored objects: decryption for an encrypted
	// set, the identity stage otherwise.
	Stage stream.Stage
	// Items are in source name order.
	Items []Item
	// Warnings are shown before the restore starts.
	Warnings []string
}

// Refusal lists every check that failed. Nothing has been changed.
type Refusal struct {
	Problems []string
	// Causes are the errors behind some of the problems, such as a
	// *ChecksumError for the roles file.
	Causes []error
}

// Unwrap returns the causes.
func (r *Refusal) Unwrap() []error { return r.Causes }

func (r *Refusal) Error() string {
	if len(r.Problems) == 1 {
		return "restore refused: " + r.Problems[0]
	}
	return "restore refused:\n  - " + strings.Join(r.Problems, "\n  - ")
}

// IsRefusal reports whether err is a Refusal.
func IsRefusal(err error) bool {
	var r *Refusal
	return errors.As(err, &r)
}

// Build checks the restore against the set, the target and, when the roles
// file is requested, the roles file read for it, and returns a plan, or a
// Refusal listing every failed check.
func Build(m *manifest.Manifest, opts Options, target Target, roles RolesInput) (*Plan, error) {
	var problems []string
	var causes []error
	refuse := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	plan := &Plan{Manifest: m, Globals: opts.Globals, NoOwner: opts.NoOwner, NoACL: opts.NoACL}

	// Encryption.
	stage, encErr := Decryption(m, opts.Identities)
	if encErr != nil {
		refuse("%s", encErr.Error())
	}
	plan.Stage = stage

	// Version rule.
	src, dst := m.Server.Major(), target.Version.Major
	switch {
	case dst < pgclient.MinMajor || dst > pgclient.MaxMajor:
		refuse("the target server runs PostgreSQL %d, outside the supported range %d to %d (the set was taken from PostgreSQL %d)",
			dst, pgclient.MinMajor, pgclient.MaxMajor, src)
	case dst < src:
		refuse("the set was taken from PostgreSQL %d and the target server runs PostgreSQL %d; restoring onto an older major version is not supported",
			src, dst)
	}

	// Database selection.
	inSet := map[string]manifest.Database{}
	for _, d := range m.Databases {
		inSet[d.Name] = d
	}
	var selected []manifest.Database
	if len(opts.Databases) == 0 {
		var unavailable []string
		for _, d := range m.Databases {
			if d.Stored() {
				selected = append(selected, d)
			} else {
				unavailable = append(unavailable, d.Name)
			}
		}
		if len(unavailable) > 0 {
			plan.Warnings = append(plan.Warnings, fmt.Sprintf("not available in set %s (failed at backup): %s",
				m.SetID, strings.Join(unavailable, ", ")))
		}
	} else {
		var missing, failed []string
		seen := map[string]bool{}
		for _, name := range opts.Databases {
			if seen[name] {
				continue
			}
			seen[name] = true
			d, ok := inSet[name]
			switch {
			case !ok:
				missing = append(missing, name)
			case !d.Stored():
				failed = append(failed, name)
			default:
				selected = append(selected, d)
			}
		}
		if len(missing) > 0 {
			refuse("not in set %s: %s", m.SetID, strings.Join(missing, ", "))
		}
		if len(failed) > 0 {
			refuse("failed at backup and not available in set %s: %s", m.SetID, strings.Join(failed, ", "))
		}
	}
	sort.Slice(selected, func(i, j int) bool { return selected[i].Name < selected[j].Name })
	if len(selected) == 0 && len(problems) == 0 {
		refuse("set %s holds no database to restore", m.SetID)
	}

	// Renames.
	renames := map[string]string{}
	for _, r := range opts.Renames {
		if prev, dup := renames[r.Old]; dup && prev != r.New {
			refuse("database %s is renamed twice (%s:%s and %s:%s)", r.Old, r.Old, prev, r.Old, r.New)
			continue
		}
		renames[r.Old] = r.New
		if !slices.ContainsFunc(selected, func(d manifest.Database) bool { return d.Name == r.Old }) {
			refuse("rename %s:%s names database %s, which is not being restored", r.Old, r.New, r.Old)
		}
	}
	byTarget := map[string][]string{}
	for _, d := range selected {
		name := d.Name
		if n, ok := renames[d.Name]; ok {
			name = n
		}
		byTarget[name] = append(byTarget[name], d.Name)
		plan.Items = append(plan.Items, Item{Source: d, Target: name})
	}
	for _, name := range sortedKeys(byTarget) {
		if srcs := byTarget[name]; len(srcs) > 1 {
			refuse("two databases would be restored as %s (%s)", name, strings.Join(srcs, ", "))
		}
	}

	// Target state.
	var blocked []string
	for i := range plan.Items {
		it := &plan.Items[i]
		existing, exists := target.Databases[it.Target]
		create := FromArchive
		if it.Renamed() {
			create = FromManifest
		}
		switch {
		case !exists:
			it.Mode = create
		case opts.Clean && it.Target == target.ConnDatabase && !existing.Empty:
			refuse("--clean cannot replace database %s, which the target connection uses; connect the target through another database "+
				"(for example template1 or a maintenance database) or leave %s out with --databases", it.Target, it.Target)
		case opts.Clean && it.Target != target.ConnDatabase:
			it.Mode, it.Drop = create, true
		case existing.Empty:
			it.Mode = IntoExisting
		default:
			blocked = append(blocked, it.Target)
		}
		if it.Renamed() {
			plan.Warnings = append(plan.Warnings, fmt.Sprintf("%s is restored as %s: settings and privileges attached to the database itself "+
				"(ALTER DATABASE ... SET, comment, GRANT ... ON DATABASE) are not carried over", it.Source.Name, it.Target))
		}
	}
	if len(blocked) > 0 {
		refuse("target databases are not empty: %s; use --clean to drop and replace them, or --rename to restore beside them",
			strings.Join(blocked, ", "))
	}

	// Roles file.
	if opts.Globals.Requested() {
		switch {
		case !m.Globals.Stored():
			refuse("--globals was given but set %s has no stored roles file", m.SetID)
		case encErr != nil:
			// The roles file cannot be read; the encryption refusal says why.
		case roles.Err != nil:
			refuse("%s", roles.Err.Error())
			causes = append(causes, roles.Err)
		case roles.File == nil:
			refuse("the roles file of set %s was not read", m.SetID)
		default:
			plan.Roles = roles.File.Filter(opts.Globals, target.Roles, target.SessionUser)
			if opts.Globals == GlobalsReplace && slices.Contains(plan.Roles.Unchanged, target.SessionUser) {
				plan.Warnings = append(plan.Warnings, fmt.Sprintf("role %s is left unchanged: the target connection logs in as %s, "+
					"and giving it the source's password or attributes would break the rest of the restore", target.SessionUser, target.SessionUser))
			}
			if m.Globals.RolePasswords != nil && !*m.Globals.RolePasswords {
				plan.Warnings = append(plan.Warnings, "the roles file has no passwords: the roles it creates have none "+
					"and cannot log in with a password until one is set")
			}
		}
	}

	// Owner roles: they must exist on the target or be created by the roles
	// file. Without a readable roles file, the refusal above already stops
	// the restore.
	if !opts.NoOwner && (!opts.Globals.Requested() || plan.Roles != nil) {
		var missing []string
		for _, it := range plan.Items {
			o := it.Source.Owner
			switch {
			case o == "", slices.Contains(target.Roles, o), slices.Contains(missing, o):
			case plan.Roles != nil && slices.Contains(plan.Roles.File, o):
			default:
				missing = append(missing, o)
			}
		}
		if len(missing) > 0 {
			sort.Strings(missing)
			if opts.Globals.Requested() {
				refuse("owner roles missing on the target and not created by the roles file: %s; restore without ownership with --no-owner",
					strings.Join(missing, ", "))
			} else {
				refuse("owner roles missing on the target: %s; restore them with --globals or restore without ownership with --no-owner",
					strings.Join(missing, ", "))
			}
		}
	}

	if len(problems) > 0 {
		return nil, &Refusal{Problems: problems, Causes: causes}
	}
	return plan, nil
}

func sortedKeys(m map[string][]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
