package dotenv

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// LocalMarkerLine introduces the local-only section. Everything after the first
// marker line belongs to that section, and sync writes exactly one marker.
const LocalMarkerLine = "# coon:local — keys below are local-only: never pushed, survive sync"

// localMarkerPrefix identifies a marker line without depending on its wording.
const localMarkerPrefix = "# coon:local"

// shadowPrefix starts a shadow comment, the metadata line above a local key
// that shadows a server key.
const shadowPrefix = "# coon:shadowed "

// shadowSuffixPattern captures the serialized value and revision of a shadow
// comment. The greedy group is deliberate: a quoted value may itself contain
// " (server rev N)".
var shadowSuffixPattern = regexp.MustCompile(`^(.*) \(server rev (\d+)\)$`)

// SplitLocal splits a generated file into its managed part and its local
// section.
//
// Everything after the first marker line is local content (the marker itself is
// not included). Further marker lines are dropped, so a user-inserted duplicate
// normalizes back to one marker on the next write, and the trailing newline
// artifact is trimmed. A file without a marker returns the whole text as
// managed with markerPresent false.
func SplitLocal(raw string) (managed string, local []string, markerPresent bool) {
	lines := splitLines(raw)
	idx := -1
	for i, line := range lines {
		if isLocalMarker(line) {
			idx = i
			break
		}
	}
	if idx < 0 {
		return raw, nil, false
	}

	managed = strings.Join(lines[:idx], "\n")
	for _, line := range lines[idx+1:] {
		if isLocalMarker(line) {
			continue
		}
		local = append(local, line)
	}
	for len(local) > 0 && local[len(local)-1] == "" {
		local = local[:len(local)-1]
	}
	return managed, local, true
}

// isLocalMarker reports whether line is the local-section marker.
func isLocalMarker(line string) bool {
	return strings.HasPrefix(strings.TrimSpace(line), localMarkerPrefix)
}

// LineKey extracts the key an assignment line defines. Comments, blank lines
// and anything without a valid "KEY=" prefix report false. This is the lenient
// read sync uses on the local section, where values are preserved verbatim and
// never re-validated.
func LineKey(line string) (string, bool) {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "#") {
		return "", false
	}
	line = strings.TrimPrefix(line, "export ")

	key, _, found := strings.Cut(line, "=")
	if !found {
		return "", false
	}
	key = strings.TrimSpace(key)
	if !keyPattern.MatchString(key) {
		return "", false
	}
	return key, true
}

// BuildShadowComment renders the metadata line placed above a local key that
// shadows a server key. The value is passed already serialized, so the line is
// copy-pasteable and newline/#-safe.
func BuildShadowComment(key, serializedValue string, rev int) string {
	return fmt.Sprintf("%s%s=%s (server rev %d)", shadowPrefix, key, serializedValue, rev)
}

// ParseShadowComment decodes a shadow comment. It reports false for any other
// line, including one whose value does not unquote.
func ParseShadowComment(line string) (key, value string, rev int, ok bool) {
	rest, found := strings.CutPrefix(strings.TrimSpace(line), shadowPrefix)
	if !found {
		return "", "", 0, false
	}
	m := shadowSuffixPattern.FindStringSubmatch(rest)
	if m == nil {
		return "", "", 0, false
	}

	key, serialized, found := strings.Cut(m[1], "=")
	if !found {
		return "", "", 0, false
	}
	key = strings.TrimSpace(key)
	if !keyPattern.MatchString(key) {
		return "", "", 0, false
	}
	rev, err := strconv.Atoi(m[2])
	if err != nil {
		return "", "", 0, false
	}
	value, err = parseValue(serialized, 0)
	if err != nil {
		return "", "", 0, false
	}
	return key, value, rev, true
}

// IsShadowComment reports whether line is a shadow-comment metadata line,
// parseable or not: sync always regenerates these from live server data.
func IsShadowComment(line string) bool {
	return strings.HasPrefix(strings.TrimSpace(line), shadowPrefix)
}

// Render builds a complete generated file: both header lines, the managed keys,
// and — only when local is non-empty — the blank separator, the marker and the
// local lines. Passing no local lines drops the marker entirely.
func Render(appID, envName string, rev int, values map[string]string, local []string) string {
	var b strings.Builder
	b.WriteString(RenderHeader(appID, envName, rev))
	b.WriteString(Serialize(values))
	if len(local) == 0 {
		return b.String()
	}

	b.WriteString("\n")
	b.WriteString(LocalMarkerLine)
	b.WriteString("\n")
	for _, line := range local {
		b.WriteString(line)
		b.WriteString("\n")
	}
	return b.String()
}
