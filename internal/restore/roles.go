package restore

import (
	"regexp"
)

// sqlstateDuplicateObject is raised by CREATE ROLE for a role that exists.
const sqlstateDuplicateObject = "42710"

// psqlErrorLine matches an error psql prints with VERBOSITY=verbose, for
// example "ERROR:  42710: role "app" already exists". psql prefixes the
// input location ("psql:file:12: ") when reading a named file.
var psqlErrorLine = regexp.MustCompile(`^(?:psql:[^:]*:\d+: )?(ERROR|FATAL|PANIC):  ([0-9A-Z]{5}): (.*)$`)

// StatementError is one failed statement in psql's output.
type StatementError struct {
	SQLState string
	// Line is the error line as psql printed it.
	Line string
}

// ParsePsqlError reads one standard error line of psql. ok is false for
// lines that are not an error (notices, DETAIL, LOCATION and so on).
func ParsePsqlError(line string) (StatementError, bool) {
	m := psqlErrorLine.FindStringSubmatch(line)
	if m == nil {
		return StatementError{}, false
	}
	return StatementError{SQLState: m[2], Line: line}, true
}

// Duplicate reports whether the statement failed because the object exists.
func (e StatementError) Duplicate() bool { return e.SQLState == sqlstateDuplicateObject }

// RolesOutcome is the result of applying the roles file.
type RolesOutcome struct {
	// Requested is set when --globals was given.
	Requested bool
	Mode      GlobalsMode
	// Created, Replaced and Unchanged are the roles of the file by what the
	// restore did with their statements (see RolesSelection).
	Created, Replaced, Unchanged []string
	// Duplicates counts statements that failed because the object exists.
	Duplicates int
	// Errors are the other failed statements.
	Errors []StatementError
	// Err is set when the step could not run to the end (the object could
	// not be read or verified, or psql exited non-zero).
	Err error
}

// OK reports whether the roles step, if requested, succeeded.
func (o RolesOutcome) OK() bool { return o.Err == nil && len(o.Errors) == 0 }

// collect classifies psql's standard error lines.
func (o *RolesOutcome) collect(line string) {
	e, ok := ParsePsqlError(line)
	switch {
	case !ok:
	case e.Duplicate():
		o.Duplicates++
	default:
		o.Errors = append(o.Errors, e)
	}
}
