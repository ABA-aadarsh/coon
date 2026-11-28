package dotenv

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// ConflictHeaderPrefix starts a conflict file.
const ConflictHeaderPrefix = "# coon conflict: app="

// conflictSeparator ends the local side of a conflict file.
const conflictSeparator = "======="

var (
	conflictLocalPattern  = regexp.MustCompile(`^<<<<<<< local \(rev (\d+)\)$`)
	conflictRemotePattern = regexp.MustCompile(`^>>>>>>> remote \(rev (\d+)\)$`)
)

// Conflict is a parsed .coon.<app>.conflict-resolve file: both sides of a
// diverged push plus the revisions the next CAS and the rewritten file need.
type Conflict struct {
	// Local is the pushed file's parsed values (managed section only).
	Local map[string]string
	// Remote is the server's current values.
	Remote map[string]string
	// LocalRev is the revision the local file's header carried.
	LocalRev int
	// RemoteRev is the revision the server was at when the conflict was written.
	RemoteRev int
}

// ParseConflict decodes a conflict file written by `coon push` or `coon
// resolve`. Both sides are parsed with the dotenv grammar; malformed markers or
// values are errors, never silently empty sides.
func ParseConflict(raw string) (*Conflict, error) {
	const (
		beforeLocal = iota
		inLocal
		inRemote
		afterRemote
	)

	c := &Conflict{}
	state := beforeLocal
	var localLines, remoteLines []string

	for i, line := range splitLines(raw) {
		n := i + 1
		trimmed := strings.TrimSpace(line)
		switch state {
		case beforeLocal:
			if trimmed == "" || strings.HasPrefix(trimmed, "#") {
				continue
			}
			m := conflictLocalPattern.FindStringSubmatch(trimmed)
			if m == nil {
				return nil, fmt.Errorf("conflict file: unexpected content at line %d before the local marker", n)
			}
			c.LocalRev, _ = strconv.Atoi(m[1])
			state = inLocal
		case inLocal:
			if trimmed == conflictSeparator {
				state = inRemote
				continue
			}
			localLines = append(localLines, line)
		case inRemote:
			if m := conflictRemotePattern.FindStringSubmatch(trimmed); m != nil {
				c.RemoteRev, _ = strconv.Atoi(m[1])
				state = afterRemote
				continue
			}
			if trimmed == conflictSeparator {
				return nil, fmt.Errorf("conflict file: second separator at line %d", n)
			}
			remoteLines = append(remoteLines, line)
		case afterRemote:
			// Trailing text after the remote marker is ignored: the file is
			// already unambiguous and the markers are authoritative.
		}
	}

	switch state {
	case beforeLocal:
		return nil, errors.New("conflict file: missing local marker")
	case inLocal:
		return nil, fmt.Errorf("conflict file: missing %q separator", conflictSeparator)
	case inRemote:
		return nil, errors.New("conflict file: missing remote marker")
	}

	local, err := Parse(strings.Join(localLines, "\n"), nil)
	if err != nil {
		return nil, fmt.Errorf("conflict file, local side: %w", err)
	}
	remote, err := Parse(strings.Join(remoteLines, "\n"), nil)
	if err != nil {
		return nil, fmt.Errorf("conflict file, remote side: %w", err)
	}
	c.Local, c.Remote = local, remote
	return c, nil
}

// RenderConflict builds the conflict file for a diverged push. Both sides are
// serialized sorted with no header, wrapped in git-style markers.
func RenderConflict(appID, envName string, localRev int, local map[string]string, remoteRev int, remote map[string]string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s%s env=%s\n", ConflictHeaderPrefix, appID, envName)
	fmt.Fprintf(&b, "<<<<<<< local (rev %d)\n", localRev)
	b.WriteString(Serialize(local))
	b.WriteString(conflictSeparator)
	b.WriteByte('\n')
	b.WriteString(Serialize(remote))
	fmt.Fprintf(&b, ">>>>>>> remote (rev %d)\n", remoteRev)
	return b.String()
}

// DetectUnresolvedMarkers reports the first git-style marker left in a manual
// resolve file. It returns line 0 and a nil error when the file is clean, and a
// line number with an error when a marker remains.
func DetectUnresolvedMarkers(raw string) (int, error) {
	for i, line := range splitLines(raw) {
		if strings.Contains(line, "<<<<<<<") ||
			strings.Contains(line, conflictSeparator) ||
			strings.Contains(line, ">>>>>>>") {
			return i + 1, fmt.Errorf("unresolved markers remain at line %d", i+1)
		}
	}
	return 0, nil
}
