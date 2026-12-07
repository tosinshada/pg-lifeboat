package restore

import (
	"bytes"
	"fmt"
	"slices"
	"sort"
	"strings"
)

// GlobalsMode is how the roles file is applied (design D3).
type GlobalsMode int

// Roles file modes.
const (
	// GlobalsOff: the roles file is not applied.
	GlobalsOff GlobalsMode = iota
	// GlobalsMissing: only roles missing on the target are created; existing
	// roles are left unchanged.
	GlobalsMissing
	// GlobalsReplace: the roles file is applied as written, so existing roles
	// get the source's attributes, passwords and settings.
	GlobalsReplace
)

// Requested reports whether the roles file is applied.
func (g GlobalsMode) Requested() bool { return g != GlobalsOff }

func (g GlobalsMode) String() string {
	switch g {
	case GlobalsMissing:
		return "missing"
	case GlobalsReplace:
		return "replace"
	default:
		return "off"
	}
}

// ParseGlobalsMode parses the value given to --globals.
func ParseGlobalsMode(s string) (GlobalsMode, error) {
	switch s {
	case "missing":
		return GlobalsMissing, nil
	case "replace":
		return GlobalsReplace, nil
	}
	return GlobalsOff, fmt.Errorf("invalid --globals value %q: use missing (create missing roles, the default for --globals) "+
		"or replace (also overwrite existing roles), as in --globals=replace", s)
}

// unitKind is the kind of a piece of the roles file (design D1).
type unitKind int

const (
	// unitGap is whitespace and comments between statements.
	unitGap unitKind = iota
	// unitMeta is a psql meta-command line, such as \restrict.
	unitMeta
	// unitStatement is one SQL statement, up to and including its ';'.
	unitStatement
)

// unit is one piece of the roles file, with its original bytes.
type unit struct {
	kind unitKind
	text []byte
	// line is the 1-based line the unit starts on.
	line int
}

// splitRolesFile cuts data into units whose concatenation is data. A ';'
// ends a statement only outside quotes, dollar quotes and comments.
func splitRolesFile(data []byte) []unit {
	var units []unit
	line := 1
	start := 0
	emit := func(kind unitKind, end int) {
		if end > start {
			units = append(units, unit{kind: kind, text: data[start:end], line: line})
			line += bytes.Count(data[start:end], []byte{'\n'})
		}
		start = end
	}
	i := 0
	for i < len(data) {
		c := data[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v':
			i++
		case c == '-' && i+1 < len(data) && data[i+1] == '-':
			i = skipLineComment(data, i)
		case c == '/' && i+1 < len(data) && data[i+1] == '*':
			i = skipBlockComment(data, i)
		case c == '\\':
			emit(unitGap, i)
			end := bytes.IndexByte(data[i:], '\n')
			if end < 0 {
				i = len(data)
			} else {
				i += end + 1
			}
			emit(unitMeta, i)
		default:
			emit(unitGap, i)
			i = statementEnd(data, i)
			emit(unitStatement, i)
		}
	}
	emit(unitGap, len(data))
	return units
}

func isIdentStart(c byte) bool {
	return c == '_' || c >= 0x80 || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isIdentChar(c byte) bool {
	return isIdentStart(c) || c == '$' || (c >= '0' && c <= '9')
}

// skipLineComment returns the index after the "--" comment at i, including
// its newline.
func skipLineComment(data []byte, i int) int {
	end := bytes.IndexByte(data[i:], '\n')
	if end < 0 {
		return len(data)
	}
	return i + end + 1
}

// skipBlockComment returns the index after the (possibly nested) "/* */"
// comment at i.
func skipBlockComment(data []byte, i int) int {
	depth := 0
	for i < len(data) {
		switch {
		case data[i] == '/' && i+1 < len(data) && data[i+1] == '*':
			depth++
			i += 2
		case data[i] == '*' && i+1 < len(data) && data[i+1] == '/':
			depth--
			i += 2
			if depth == 0 {
				return i
			}
		default:
			i++
		}
	}
	return i
}

// dollarTag returns the "$tag$" opening a dollar quote at i, or "".
func dollarTag(data []byte, i int) string {
	if i > 0 && isIdentChar(data[i-1]) {
		return "" // part of an identifier such as a$b
	}
	j := i + 1
	if j < len(data) && data[j] == '$' {
		return "$$"
	}
	if j >= len(data) || !isIdentStart(data[j]) {
		return "" // not a tag, for example a parameter $1
	}
	for j < len(data) && isIdentChar(data[j]) && data[j] != '$' {
		j++
	}
	if j < len(data) && data[j] == '$' {
		return string(data[i : j+1])
	}
	return ""
}

// statementEnd returns the index after the statement starting at i: after
// its terminating ';', or the end of data for an unterminated statement.
func statementEnd(data []byte, i int) int {
	for i < len(data) {
		c := data[i]
		switch {
		case c == ';':
			return i + 1
		case c == '\'':
			escapes := i > 0 && (data[i-1] == 'e' || data[i-1] == 'E') && (i < 2 || !isIdentChar(data[i-2]))
			i = skipQuoted(data, i, '\'', escapes)
		case c == '"':
			i = skipQuoted(data, i, '"', false)
		case c == '$':
			tag := dollarTag(data, i)
			if tag == "" {
				i++
				continue
			}
			i += len(tag)
			end := bytes.Index(data[i:], []byte(tag))
			if end < 0 {
				return len(data)
			}
			i += end + len(tag)
		case c == '-' && i+1 < len(data) && data[i+1] == '-':
			i = skipLineComment(data, i)
		case c == '/' && i+1 < len(data) && data[i+1] == '*':
			i = skipBlockComment(data, i)
		default:
			i++
		}
	}
	return len(data)
}

// skipQuoted returns the index after the literal or identifier opened by
// quote at i. A doubled quote is an escaped quote; with backslashes set
// (an E'...' literal), a backslash escapes the next byte.
func skipQuoted(data []byte, i int, quote byte, backslashes bool) int {
	i++
	for i < len(data) {
		switch {
		case backslashes && data[i] == '\\':
			i += 2
		case data[i] == quote && i+1 < len(data) && data[i+1] == quote:
			i += 2
		case data[i] == quote:
			return i + 1
		default:
			i++
		}
	}
	return len(data)
}

// token is a word, a double-quoted identifier or a single other character
// of a statement.
type token struct {
	text   string // unquoted words are lower-cased; quoted ones are unescaped
	quoted bool
	word   bool // an unquoted word
}

// tokenizer reads the leading tokens of a statement, skipping whitespace and
// comments. It does not need to understand string literals: classification
// only reads the keywords and identifier that start a statement.
type tokenizer struct {
	s []byte
	i int
}

func (t *tokenizer) skip() {
	for t.i < len(t.s) {
		c := t.s[t.i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v':
			t.i++
		case c == '-' && t.i+1 < len(t.s) && t.s[t.i+1] == '-':
			t.i = skipLineComment(t.s, t.i)
		case c == '/' && t.i+1 < len(t.s) && t.s[t.i+1] == '*':
			t.i = skipBlockComment(t.s, t.i)
		default:
			return
		}
	}
}

// next returns the next token; ok is false at the end of the statement or
// at an unterminated quoted identifier.
func (t *tokenizer) next() (tok token, ok bool) {
	t.skip()
	if t.i >= len(t.s) {
		return token{}, false
	}
	c := t.s[t.i]
	switch {
	case c == '"':
		var b strings.Builder
		t.i++
		for t.i < len(t.s) {
			if t.s[t.i] == '"' {
				if t.i+1 < len(t.s) && t.s[t.i+1] == '"' {
					b.WriteByte('"')
					t.i += 2
					continue
				}
				t.i++
				return token{text: b.String(), quoted: true}, true
			}
			b.WriteByte(t.s[t.i])
			t.i++
		}
		return token{}, false
	case isIdentStart(c):
		j := t.i
		for j < len(t.s) && isIdentChar(t.s[j]) {
			j++
		}
		w := asciiLower(t.s[t.i:j])
		t.i = j
		return token{text: w, word: true}, true
	default:
		t.i++
		return token{text: string(c)}, true
	}
}

// asciiLower folds an unquoted identifier as PostgreSQL does with a
// multibyte server encoding: ASCII letters only.
func asciiLower(b []byte) string {
	out := make([]byte, len(b))
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		out[i] = c
	}
	return string(out)
}

// is reports whether tok is the unquoted keyword kw.
func (tok token) is(kw string) bool { return tok.word && tok.text == kw }

// roleSpecKeywords are words that name no particular role when unquoted.
var roleSpecKeywords = []string{"all", "current_user", "current_role", "session_user", "public", "none", "user"}

// roleName reads the identifier naming a role.
func (t *tokenizer) roleName() (string, bool) {
	tok, ok := t.next()
	switch {
	case !ok:
		return "", false
	case tok.quoted:
		return tok.text, tok.text != ""
	case !tok.word || slices.Contains(roleSpecKeywords, tok.text):
		return "", false
	}
	// U&"..." is a Unicode-escaped identifier, which pg_dumpall never writes.
	if tok.text == "u" && t.i < len(t.s) && t.s[t.i] == '&' {
		return "", false
	}
	return tok.text, true
}

// stmtClass is how a statement is filtered (design D2).
type stmtClass int

const (
	// classPass: not about a role; always applied.
	classPass stmtClass = iota
	// classRole: about one role; applied or skipped with it.
	classRole
)

// classified is a classified statement.
type classified struct {
	class  stmtClass
	role   string
	create bool
}

// RolesFileError reports a roles file restore cannot apply safely. It never
// quotes the statement, which can hold a password.
type RolesFileError struct {
	Line   int
	Reason string
}

func (e *RolesFileError) Error() string {
	return fmt.Sprintf("the roles file cannot be applied: line %d: %s", e.Line, e.Reason)
}

// classifyStatement reads the leading keywords of a statement.
func classifyStatement(stmt []byte, line int) (classified, error) {
	t := &tokenizer{s: stmt}
	var words []token
	for range 4 {
		tok, ok := t.next()
		if !ok {
			break
		}
		words = append(words, tok)
	}
	// Re-read from the start for the identifier position.
	t = &tokenizer{s: stmt}
	advance := func(n int) {
		for range n {
			t.next()
		}
	}
	unreadable := func(what string) (classified, error) {
		return classified{}, &RolesFileError{Line: line, Reason: what + " statement whose role name cannot be read"}
	}
	at := func(i int, kw string) bool { return i < len(words) && words[i].is(kw) }

	switch {
	case (at(0, "create") || at(0, "alter") || at(0, "drop")) && (at(1, "role") || at(1, "user") || at(1, "group")):
		verb := strings.ToUpper(words[0].text) + " " + strings.ToUpper(words[1].text)
		if at(1, "user") && at(2, "mapping") && (at(3, "for") || at(3, "if")) {
			return classified{class: classPass}, nil // a user mapping, not a role
		}
		if at(0, "drop") {
			return classified{}, &RolesFileError{Line: line, Reason: verb + " statement: restore never drops roles, " +
				"and a roles file written by pg-lifeboat holds none"}
		}
		advance(2)
		name, ok := t.roleName()
		if !ok {
			return unreadable(verb)
		}
		return classified{class: classRole, role: name, create: at(0, "create")}, nil
	case at(0, "comment") && at(1, "on") && at(2, "role"):
		advance(3)
		name, ok := t.roleName()
		if !ok {
			return unreadable("COMMENT ON ROLE")
		}
		return classified{class: classRole, role: name}, nil
	case at(0, "security") && at(1, "label"):
		advance(2)
		tok, ok := t.next()
		if ok && tok.is("for") {
			t.next() // the provider
			tok, ok = t.next()
		}
		if !ok || !tok.is("on") {
			return classified{class: classPass}, nil
		}
		if tok, ok = t.next(); !ok || !tok.is("role") {
			return classified{class: classPass}, nil
		}
		name, ok := t.roleName()
		if !ok {
			return unreadable("SECURITY LABEL ON ROLE")
		}
		return classified{class: classRole, role: name}, nil
	}
	return classified{class: classPass}, nil
}

// RolesFile is a parsed roles file.
type RolesFile struct {
	units []unit
	info  []classified // per unit; zero for gaps and meta-commands
	// Roles are the roles the file creates, sorted.
	Roles []string
}

// ParseRolesFile splits and classifies a roles file. A role statement that
// cannot be attributed to a role, or that drops a role, is a
// *RolesFileError.
func ParseRolesFile(data []byte) (*RolesFile, error) {
	f := &RolesFile{units: splitRolesFile(data)}
	f.info = make([]classified, len(f.units))
	for i, u := range f.units {
		if u.kind != unitStatement {
			continue
		}
		c, err := classifyStatement(u.text, u.line)
		if err != nil {
			return nil, err
		}
		f.info[i] = c
		if c.create && !slices.Contains(f.Roles, c.role) {
			f.Roles = append(f.Roles, c.role)
		}
	}
	sort.Strings(f.Roles)
	return f, nil
}

// RolesSelection is the roles file filtered for one target (design D3).
type RolesSelection struct {
	Mode GlobalsMode
	// Script is the roles file without the skipped statements.
	Script []byte
	// File are the roles the file creates.
	File []string
	// Created are the roles the restore creates.
	Created []string
	// Replaced are existing roles given the file's attributes (replace mode).
	Replaced []string
	// Unchanged are roles in the file whose statements were skipped.
	Unchanged []string
}

// Filter keeps the statements to apply to a target whose roles are existing
// and whose connection logs in as self. The statements of self are never
// kept; in missing mode, neither are those of any existing role.
func (f *RolesFile) Filter(mode GlobalsMode, existing []string, self string) *RolesSelection {
	skip := func(role string) bool {
		return role == self || (mode == GlobalsMissing && slices.Contains(existing, role))
	}
	sel := &RolesSelection{Mode: mode, File: f.Roles}
	var b bytes.Buffer
	for i, u := range f.units {
		if c := f.info[i]; c.class == classRole && skip(c.role) {
			continue
		}
		b.Write(u.text)
	}
	sel.Script = b.Bytes()
	for _, r := range f.Roles {
		switch {
		case skip(r):
			sel.Unchanged = append(sel.Unchanged, r)
		case slices.Contains(existing, r):
			sel.Replaced = append(sel.Replaced, r)
		default:
			sel.Created = append(sel.Created, r)
		}
	}
	return sel
}
