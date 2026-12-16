package project

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
)

// appNamePattern is the spec-locked name grammar for projects and apps
// (plans/08-cli-config.md).
var appNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_\-\.]{0,63}$`)

// ValidateAppName reports whether name matches the project/app name grammar
// ^[A-Za-z0-9][A-Za-z0-9_\-.]{0,63}$, the rule .coon project and app names use.
func ValidateAppName(name string) error {
	if appNamePattern.MatchString(name) {
		return nil
	}
	return fmt.Errorf("invalid app name %q: must match %s", name, appNamePattern.String())
}

// ErrInvalidConfig is matched by every *ValidationError, so callers can treat
// malformed project files uniformly.
var ErrInvalidConfig = errors.New("invalid project file")

// ValidationError reports an invalid .coon or .coon.<app> file.
//
// Path is the file the error came from, Line the 1-based line when it could be
// located (0 when it could not) and Msg the offending field and reason.
type ValidationError struct {
	Path string
	Line int
	Msg  string
}

// Error renders "<path>:<line>: <msg>", dropping the line when unknown.
func (e *ValidationError) Error() string {
	if e.Line > 0 {
		return fmt.Sprintf("%s:%d: %s", e.Path, e.Line, e.Msg)
	}
	return fmt.Sprintf("%s: %s", e.Path, e.Msg)
}

// Is matches ErrInvalidConfig so callers can branch with errors.Is.
func (e *ValidationError) Is(target error) bool { return target == ErrInvalidConfig }

// fieldError builds a ValidationError when path is set, or a plain message when
// the same rule runs against flag input (no file to point at).
func fieldError(path string, line int, msg string) error {
	if path == "" {
		return errors.New(msg)
	}
	return &ValidationError{Path: path, Line: line, Msg: msg}
}

// ValidateUUID reports whether id is a canonical 8-4-4-4-12 UUID string.
// Any version/variant is accepted; only the shape is checked. No uuid package
// is pulled in (plans/07-cli-overview.md).
func ValidateUUID(id string) error {
	if len(id) != 36 {
		return fmt.Errorf("%q is not a UUID", id)
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return fmt.Errorf("%q is not a UUID", id)
			}
			continue
		}
		if !isHexDigit(c) {
			return fmt.Errorf("%q is not a UUID", id)
		}
	}
	return nil
}

// isHexDigit reports whether c is a hexadecimal digit.
func isHexDigit(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

// ValidateAppFile checks a parsed .coon.<app> against its nearest .coon:
// the app must be declared (name and id), the environment must exist, and the
// file's fileType must equal that environment's fileType.
func ValidateAppFile(app *AppConfig, proj *Config) error {
	if app == nil || proj == nil {
		return errors.New("validate app file: nil config")
	}
	declared, ok := proj.App(app.App.Name)
	if !ok {
		return fmt.Errorf("app '%s' in .coon.%s not declared in .coon", app.App.Name, app.App.Name)
	}
	if !strings.EqualFold(declared.ID, app.App.ID) {
		return fmt.Errorf("app '%s' in .coon.%s has id %s but .coon declares %s",
			app.App.Name, app.App.Name, app.App.ID, declared.ID)
	}
	env, ok := proj.Environment(app.Environment)
	if !ok {
		return fmt.Errorf("environment '%s' in .coon.%s not declared in .coon",
			app.Environment, app.App.Name)
	}
	if app.FileType != env.FileType {
		return fmt.Errorf("fileType mismatch in .coon.%s: file declares %q but environment '%s' in .coon is %q",
			app.App.Name, app.FileType, env.Name, env.FileType)
	}
	return nil
}

// ValidateAppFileName enforces the file-naming rule from
// plans/17-open-questions.md #6: the .coon.<app> stem must equal the app name
// declared inside the file.
func ValidateAppFileName(path string, app *AppConfig) error {
	if app == nil {
		return errors.New("validate app file name: nil config")
	}
	name, ok := AppNameFromPath(path)
	if !ok {
		return fmt.Errorf("%s: not a %s<app> file", path, AppFilePrefix)
	}
	if name != app.App.Name {
		return fmt.Errorf("%s: file stem %q does not match app name %q declared inside",
			path, name, app.App.Name)
	}
	return nil
}

// ValidateAppFileAt runs both app-file checks in the order the spec needs:
// name/stem first (17-open-questions #6), then declaration, environment and
// fileType against the project manifest.
func ValidateAppFileAt(path string, app *AppConfig, proj *Config) error {
	if err := ValidateAppFileName(path, app); err != nil {
		return err
	}
	return ValidateAppFile(app, proj)
}

// layout records where interesting JSON values start, so validation errors can
// report a line number. It is best-effort by design: a parse failure is
// reported separately, and a missing entry simply yields line 0.
type layout struct {
	raw  []byte
	top  map[string]int64
	apps []int64
	envs []int64
}

// newLayout indexes the top-level keys of raw, plus the elements of the "apps"
// and "environments" arrays.
func newLayout(raw []byte) *layout {
	l := &layout{raw: raw, top: make(map[string]int64)}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return l
	}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return l
		}
		key, ok := tok.(string)
		if !ok {
			return l
		}
		start := skipKeyColon(raw, dec.InputOffset())
		l.top[key] = start
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return l
		}
		switch key {
		case "apps":
			l.apps = elementOffsets(value, start)
		case "environments":
			l.envs = elementOffsets(value, start)
		}
	}
	return l
}

// elementOffsets records where each element of a JSON array starts, relative to
// base (the array's own offset in the full document).
func elementOffsets(array json.RawMessage, base int64) []int64 {
	dec := json.NewDecoder(bytes.NewReader(array))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('[') {
		return nil
	}
	var out []int64
	for dec.More() {
		start := skipValueGap(array, dec.InputOffset())
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return out
		}
		out = append(out, base+start)
	}
	return out
}

// skipSpace returns the offset of the first non-whitespace byte at or after off.
func skipSpace(raw []byte, off int64) int64 {
	for off < int64(len(raw)) {
		switch raw[off] {
		case ' ', '\t', '\r', '\n':
			off++
		default:
			return off
		}
	}
	return off
}

// skipValueGap skips whitespace and the single comma that precedes the next
// array element: after decoding a value the decoder's offset still sits before
// the separator, which belongs to the previous line.
func skipValueGap(raw []byte, off int64) int64 {
	for {
		off = skipSpace(raw, off)
		if off < int64(len(raw)) && raw[off] == ',' {
			off++
			continue
		}
		return off
	}
}

// skipKeyColon returns the offset of the value that follows a decoded object
// key, stepping over the colon.
func skipKeyColon(raw []byte, off int64) int64 {
	off = skipSpace(raw, off)
	if off < int64(len(raw)) && raw[off] == ':' {
		off = skipSpace(raw, off+1)
	}
	return off
}

// topLine returns the 1-based line of a top-level key's value (0 if unknown).
func (l *layout) topLine(key string) int {
	if l == nil {
		return 0
	}
	off, ok := l.top[key]
	if !ok {
		return 0
	}
	return lineAt(l.raw, off)
}

// elemLine returns the 1-based line where element i of the named array starts
// (0 if unknown).
func (l *layout) elemLine(key string, i int) int {
	if l == nil {
		return 0
	}
	var offsets []int64
	switch key {
	case "apps":
		offsets = l.apps
	case "environments":
		offsets = l.envs
	}
	if i < 0 || i >= len(offsets) {
		return 0
	}
	return lineAt(l.raw, offsets[i])
}

// lineAt converts a byte offset into a 1-based line number.
func lineAt(raw []byte, off int64) int {
	if len(raw) == 0 || off < 0 {
		return 0
	}
	if off > int64(len(raw)) {
		off = int64(len(raw))
	}
	return 1 + strings.Count(string(raw[:off]), "\n")
}

// decodeError turns a JSON decode failure into a *ValidationError with a
// best-effort line: syntax errors carry an exact offset, type errors carry the
// field path, unknown-field errors carry the field name.
func decodeError(path string, raw []byte, err error) error {
	var syntax *json.SyntaxError
	if errors.As(err, &syntax) {
		return fieldError(path, lineAt(raw, syntax.Offset), syntax.Error())
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return fieldError(path, 0, "invalid JSON: file is empty or truncated")
	}
	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &typeErr) {
		msg := typeErr.Error()
		if typeErr.Field != "" {
			msg = typeErr.Field + ": " + msg
		}
		return fieldError(path, lineAt(raw, typeErr.Offset), msg)
	}
	msg := err.Error()
	if field, ok := strings.CutPrefix(msg, "json: unknown field "); ok {
		field = strings.Trim(field, `"`)
		return fieldError(path, newLayout(raw).topLine(field), msg)
	}
	return fieldError(path, 0, msg)
}
