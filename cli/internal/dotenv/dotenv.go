// Package dotenv implements the .env / .dev.vars grammar shared by every
// coon-generated file (plans/10-sync-push-resolve.md): a deterministic
// serializer, a tolerant parser, the managed header, the local section with its
// shadow comments, and the push-conflict file format.
package dotenv

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// keyPattern is the only valid assignment key shape.
var keyPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// bareValuePattern matches values the serializer can emit unquoted. The empty
// value matches too: `KEY=` is legal.
var bareValuePattern = regexp.MustCompile(`^[A-Za-z0-9_\-./@:]*$`)

// ParseError reports a malformed dotenv line with its 1-based number.
type ParseError struct {
	// Line is the 1-based line of the offending input.
	Line int
	// Msg is the reason, without the line prefix.
	Msg string
}

// Error renders "invalid line N: <reason>".
func (e *ParseError) Error() string { return fmt.Sprintf("invalid line %d: %s", e.Line, e.Msg) }

// Serialize renders values as dotenv lines with keys sorted alphabetically, so
// output is deterministic and diffable. Every line ends with "\n"; an empty map
// renders as "". No export prefix is ever emitted.
func Serialize(values map[string]string) string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	var b strings.Builder
	for _, key := range keys {
		b.WriteString(key)
		b.WriteByte('=')
		b.WriteString(SerializeValue(values[key]))
		b.WriteByte('\n')
	}
	return b.String()
}

// needsEscapeAvoidance reports values that would otherwise require an escape
// sequence in double quotes that common dotenv parsers do not decode.
func needsEscapeAvoidance(value string) bool {
	return strings.ContainsAny(value, "\\\"\t")
}

// canSingleQuote reports whether value can be represented literally inside
// single quotes for the coon grammar. Dollars stay double-quoted so \$ remains
// escaped for dotenv-expand and shells; apostrophes and line breaks cannot be
// single-quoted by the coon parser.
func canSingleQuote(value string) bool {
	return !strings.ContainsAny(value, "'\n\r$")
}

// SerializeValue renders one value: bare when it matches the safe character
// set, single-quoted when it would otherwise need an escape that common dotenv
// parsers do not decode, otherwise double-quoted with the escapes from
// plans/10. Escaping "$" is what keeps `$VAR` literal through a parse round
// trip.
func SerializeValue(value string) string {
	if bareValuePattern.MatchString(value) {
		return value
	}
	if needsEscapeAvoidance(value) && canSingleQuote(value) {
		return "'" + value + "'"
	}

	var b strings.Builder
	b.WriteByte('"')
	for _, r := range value {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '$':
			b.WriteString(`\$`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			// Common dotenv parsers decode \n and \r only; a literal tab works
			// in coon, dotenv 16, dotenv-expand, and shells.
			b.WriteRune('\t')
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// Parse decodes raw dotenv text.
//
// Blank lines and #-comments are skipped, an optional leading "export " is
// tolerated, values may be bare, double-quoted or single-quoted, and a
// duplicate key keeps the last occurrence while warn (when non-nil) is told the
// key. CRLF and LF both work. The first malformed line aborts with a
// *ParseError carrying its 1-based number.
func Parse(raw string, warn func(key string)) (map[string]string, error) {
	values := make(map[string]string)
	for i, line := range splitLines(raw) {
		n := i + 1
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")

		key, rawValue, found := strings.Cut(line, "=")
		if !found {
			return nil, &ParseError{Line: n, Msg: "no '='"}
		}
		key = strings.TrimSpace(key)
		if !keyPattern.MatchString(key) {
			return nil, &ParseError{Line: n, Msg: fmt.Sprintf("invalid key %q", key)}
		}

		value, err := parseValue(rawValue, n)
		if err != nil {
			return nil, err
		}
		if _, duplicate := values[key]; duplicate && warn != nil {
			warn(key)
		}
		values[key] = value
	}
	return values, nil
}

// parseValue decodes the text after the first "=" on line n. Whitespace
// around the value is never part of it: it is trimmed BEFORE the quoted/
// unquoted decision, so `KEY = "admin"` parses to admin, not to the literal
// "admin". Whitespace inside quotes is preserved verbatim — quoting is what
// protects it.
func parseValue(raw string, line int) (string, error) {
	raw = strings.TrimSpace(raw)
	switch {
	case strings.HasPrefix(raw, `"`):
		return parseDoubleQuoted(raw, line)
	case strings.HasPrefix(raw, `'`):
		return parseSingleQuoted(raw, line)
	default:
		return raw, nil
	}
}

// parseDoubleQuoted decodes a double-quoted value, unescaping \n \r \t \\ \" \$
// and dropping the backslash of any other escape (lenient read).
func parseDoubleQuoted(raw string, line int) (string, error) {
	var b strings.Builder
	for i := 1; i < len(raw); i++ {
		c := raw[i]
		switch c {
		case '\\':
			if i+1 >= len(raw) {
				return "", &ParseError{Line: line, Msg: "unterminated double-quoted value"}
			}
			i++
			switch raw[i] {
			case 'n':
				b.WriteByte('\n')
			case 'r':
				b.WriteByte('\r')
			case 't':
				b.WriteByte('\t')
			default:
				b.WriteByte(raw[i])
			}
		case '"':
			if err := checkNoTrailingText(raw[i+1:], line); err != nil {
				return "", err
			}
			return b.String(), nil
		default:
			b.WriteByte(c)
		}
	}
	return "", &ParseError{Line: line, Msg: "unterminated double-quoted value"}
}

// parseSingleQuoted decodes a single-quoted value: literal bytes, no escapes.
func parseSingleQuoted(raw string, line int) (string, error) {
	closing := strings.IndexByte(raw[1:], '\'')
	if closing < 0 {
		return "", &ParseError{Line: line, Msg: "unterminated single-quoted value"}
	}
	end := 1 + closing
	if err := checkNoTrailingText(raw[end+1:], line); err != nil {
		return "", err
	}
	return raw[1:end], nil
}

// checkNoTrailingText rejects anything but whitespace after a closing quote.
// Silently dropping it would lose user data.
func checkNoTrailingText(rest string, line int) error {
	if strings.TrimSpace(rest) != "" {
		return &ParseError{Line: line, Msg: "unexpected text after quoted value"}
	}
	return nil
}

// splitLines splits raw into lines without their terminators, accepting CRLF
// and LF. Every reader in this package goes through it.
func splitLines(raw string) []string {
	lines := strings.Split(raw, "\n")
	for i, line := range lines {
		lines[i] = strings.TrimSuffix(line, "\r")
	}
	return lines
}
