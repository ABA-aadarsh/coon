package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/coon/cli/internal/api"
)

// Output rules live here (plans/07-cli-overview.md): machine-parseable plain
// text on stdout, one item per line, fixed-width aligned columns clipped at the
// terminal width, and "error: <code> <message>" on stderr.

// fallbackWidth is the line width used when the terminal size is unknown.
const fallbackWidth = 80

// jsonFlagUsage is the flag description shared by every list command.
const jsonFlagUsage = "print the JSON response instead of human text"

// terminalWidth returns COLUMNS when set and sane, else fallbackWidth. The
// standard library has no portable terminal-size query (golang.org/x/term is
// not a dependency), so the environment is the only hint.
func terminalWidth() int {
	if raw := os.Getenv("COLUMNS"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			return n
		}
	}
	return fallbackWidth
}

// truncate clips s to width runes, marking the clip with "..." so a truncated
// value is never mistaken for a complete one.
func truncate(s string, width int) string {
	if width <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= width {
		return s
	}
	if width <= 3 {
		return string(runes[:width])
	}
	return string(runes[:width-3]) + "..."
}

// writeRows writes rows as fixed-width columns: every column but the last is
// padded to its widest cell, and each line is clipped at the terminal width so
// lists never wrap. rows[0] is treated as the header row.
func writeRows(w io.Writer, rows [][]string) error {
	if len(rows) == 0 {
		return nil
	}
	width := terminalWidth()
	cols := 0
	for _, row := range rows {
		if len(row) > cols {
			cols = len(row)
		}
	}
	widths := make([]int, cols)
	for _, row := range rows {
		for i, cell := range row {
			if n := len([]rune(cell)); n > widths[i] {
				widths[i] = n
			}
		}
	}
	for _, row := range rows {
		var builder strings.Builder
		for i, cell := range row {
			if i > 0 {
				builder.WriteString("  ")
			}
			if i == len(row)-1 {
				builder.WriteString(cell)
				break
			}
			builder.WriteString(cell)
			builder.WriteString(strings.Repeat(" ", widths[i]-len([]rune(cell))))
		}
		line := strings.TrimRight(builder.String(), " ")
		if _, err := fmt.Fprintln(w, truncate(line, width)); err != nil {
			return err
		}
	}
	return nil
}

// writeJSON prints v as indented JSON with a trailing newline.
func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// labelLine renders one "<label>:  <value>" identity line at a fixed column so
// email/role/scopes line up (plans/09-cli-auth.md).
func labelLine(label, value string) string {
	return fmt.Sprintf("%-9s%s", label+":", value)
}

// accessFlags renders a scope's grants as the compact "r/w", "r" or "w" form.
func accessFlags(canRead, canWrite bool) string {
	switch {
	case canRead && canWrite:
		return "r/w"
	case canRead:
		return "r"
	case canWrite:
		return "w"
	default:
		return "-"
	}
}

// appList renders a scope's narrowed app list, or "all" for a whole-project
// grant (empty appIds).
func appList(ids []string) string {
	if len(ids) == 0 {
		return "all"
	}
	return strings.Join(ids, ",")
}

// scopesLine renders the access summary of `coon whoami`:
// "acme (r/w: api) | other (r: all)". Admins and the owner have no scope rows —
// their role bypasses scopes — so that case says so instead of looking empty.
func scopesLine(user api.User, scopes []api.ScopeSummary) string {
	if len(scopes) == 0 {
		if user.Role == "admin" || user.Role == "owner" {
			return "(none — role bypass)"
		}
		return "(none)"
	}
	parts := make([]string, 0, len(scopes))
	for _, s := range scopes {
		parts = append(parts, fmt.Sprintf("%s (%s: %s)", s.ProjectName, accessFlags(s.CanRead, s.CanWrite), appList(s.AppIDs)))
	}
	return strings.Join(parts, " | ")
}

// formatDate renders an epoch-ms timestamp as a UTC date; zero means "unknown"
// (the server uses 0 for rows it never stamped).
func formatDate(ms int64) string {
	if ms == 0 {
		return "-"
	}
	return time.UnixMilli(ms).UTC().Format("2006-01-02")
}

// formatTimestamp renders an epoch-ms timestamp as UTC RFC 3339.
func formatTimestamp(ms int64) string {
	if ms == 0 {
		return "-"
	}
	return time.UnixMilli(ms).UTC().Format(time.RFC3339)
}

// metaSummary renders an audit event's meta object as one compact field. Values
// never appear here: the server's audit meta carries ids, flags and counts only
// (plans/06-audit.md), and the CLI prints it verbatim.
func metaSummary(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return "-"
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, trimmed); err != nil {
		return "-"
	}
	return buf.String()
}

// detailsSummary renders a server error's details object as "k=v, k=v" or, for
// VALIDATION's array of field errors, "path: message; ...". Server error details
// never carry env values (plans/05-server-api.md), so they are safe to print.
func detailsSummary(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return ""
	}

	var object map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &object); err == nil {
		keys := make([]string, 0, len(object))
		for k := range object {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			parts = append(parts, k+"="+scalar(rawValue(object[k])))
		}
		return strings.Join(parts, ", ")
	}

	var fields []struct {
		Path    string `json:"path"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(trimmed, &fields); err == nil {
		parts := make([]string, 0, len(fields))
		for _, f := range fields {
			if f.Path == "" {
				parts = append(parts, f.Message)
				continue
			}
			parts = append(parts, f.Path+": "+f.Message)
		}
		return strings.Join(parts, "; ")
	}
	return string(trimmed)
}

// rawValue returns raw for non-JSON callers, or null.
func rawValue(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return json.RawMessage("null")
	}
	return raw
}

// scalar renders one details value: strings unquoted, everything else as raw
// JSON. It is used only for human error lines.
func scalar(raw json.RawMessage) string {
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		return string(raw)
	}
	return buf.String()
}

// failure shapes err for the user in plans/07's "error: <code> <message>" form
// and attaches the stable exit code, so main's single print line is the whole
// message. Server error details (conflict reasons, field errors) are appended.
func failure(err error) error {
	if err == nil {
		return nil
	}
	var apiErr *api.Error
	if errors.As(err, &apiErr) {
		msg := strings.TrimSpace(apiErr.Code + " " + apiErr.Message)
		if msg == "" {
			msg = apiErr.Error()
		}
		if summary := detailsSummary(apiErr.Details); summary != "" {
			msg += " (" + summary + ")"
		}
		return &ExitError{Code: ExitCodeFor(err), Err: errors.New(msg), Cause: apiErr}
	}
	return WithExitCode(ExitCodeFor(err), err)
}

// ErrorLine writes err as the spec's full "error: <code> <message>" line. main
// prints every returned error itself, so this is for diagnostics a command
// reports without failing (for example a logout whose server call was ignored).
func ErrorLine(w io.Writer, err error) {
	if err == nil {
		return
	}
	fmt.Fprintf(w, "error: %v\n", failure(err))
}

// verbose reports whether --verbose was requested.
func verbose(cmd *cobra.Command) bool {
	on, err := cmd.Flags().GetBool("verbose")
	return err == nil && on
}
