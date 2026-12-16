package cli

import (
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/coon/cli/internal/api"
	"github.com/coon/cli/internal/errlog"
	"github.com/coon/cli/internal/version"
)

// errorLogEnvVar opts a machine out of the local failure log entirely.
const errorLogEnvVar = "COON_NO_ERROR_LOG"

// defaultErrorsLimit is how many recent entries `coon errors` prints by
// default; also the sentinel the --clear mutual-exclusion check compares to.
const defaultErrorsLimit = 20

// recordFailure appends one best-effort entry to the local failure log at the
// single point every command error passes through (Execute). It never changes
// the command's outcome: every error from the write itself is dropped. Only
// the command path is recorded — never arguments, secret values, or tokens.
func recordFailure(cmd *cobra.Command, err error) {
	if err == nil || os.Getenv(errorLogEnvVar) == "1" {
		return
	}
	entry := errlog.Entry{
		Ts:      time.Now().UTC().Format(time.RFC3339),
		Version: version.Version,
		Cmd:     commandPath(cmd),
		Server:  failureServer(cmd),
		Code:    int(ExitCodeFor(err)),
		Class:   classifyError(err),
		Err:     err.Error(),
	}
	_ = errlog.Append(entry)
}

// commandPath is the cobra path without the binary name: "coon admin slot
// add" becomes "admin slot add". A failure attached to the root (a bare typo
// like `coon <cmd>`) keeps the bare name so the row is never empty.
func commandPath(cmd *cobra.Command) string {
	if cmd == nil {
		return "(unknown)"
	}
	root := cmd.Root().Name()
	if full := cmd.CommandPath(); full != root {
		return strings.TrimPrefix(full, root+" ")
	}
	return root
}

// failureServer names the server the failing command would have used, by
// delegating to resolveServer's spec-locked order (--server flag, project
// .coon, registry default, single-server registry). Errors are dropped: this
// is metadata on a diagnostic, not a decision, and a command that failed
// before resolving a server simply logs without one.
func failureServer(cmd *cobra.Command) string {
	if cmd == nil {
		return ""
	}
	srv, err := resolveServer(cmd)
	if err != nil {
		return ""
	}
	return srv.Name
}

// classifyError names the failure family for aggregation: the server's stable
// error code when one is present, else the family implied by the exit code.
// failure() flattens api.Error into a message, so the code is recovered from
// ExitError.Cause when the typed error no longer sits in the chain itself.
func classifyError(err error) string {
	if code := serverErrorCode(err); code != "" {
		return "api:" + code
	}
	switch ExitCodeFor(err) {
	case ExitAuth:
		return "auth"
	case ExitForbidden:
		return "forbidden"
	case ExitConflict:
		return "conflict"
	case ExitNetwork:
		return "network"
	default:
		return "config"
	}
}

// serverErrorCode digs the stable api code out of an error, through both the
// unwrap chain and the Cause attached by failure(). Empty means "no code".
func serverErrorCode(err error) string {
	var apiErr *api.Error
	if errors.As(err, &apiErr) && apiErr.Code != "" {
		return apiErr.Code
	}
	var exitErr *ExitError
	if errors.As(err, &exitErr) && exitErr.Cause != nil &&
		errors.As(exitErr.Cause, &apiErr) {
		return apiErr.Code
	}
	return ""
}

// newErrorsCmd builds `coon errors`: read and summarise the local failure log.
func newErrorsCmd() *cobra.Command {
	var (
		top    bool
		since  string
		asJSON bool
		clear  bool
		limit  int
	)
	cmd := &cobra.Command{
		Use:   "errors",
		Short: "Inspect the local log of failed commands",
		Long: "Every failed coon command appends one line to errors.jsonl in the coon\n" +
			"config directory (never arguments, secret values, or tokens; set\n" +
			"COON_NO_ERROR_LOG=1 to disable). This command reads it back:\n" +
			"recent failures by default, --top for counts per class and command,\n" +
			"--since to filter, --clear to empty the log.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if clear && (top || since != "" || limit != defaultErrorsLimit) {
				return failure(errors.New("--clear cannot be combined with --top, --since or --limit"))
			}
			if clear {
				return runErrorsClear(cmd)
			}
			entries, err := errlog.Load()
			if err != nil {
				return failure(err)
			}
			if since != "" {
				window, err := parseSince(since)
				if err != nil {
					return failure(err)
				}
				entries = filterSince(entries, time.Now().UTC(), window)
			}
			if top {
				return printErrorGroups(cmd, entries, asJSON)
			}
			return printRecentErrors(cmd, entries, limit, asJSON)
		},
	}
	flags := cmd.Flags()
	flags.BoolVar(&top, "top", false, "aggregate counts per class, command and server")
	flags.StringVar(&since, "since", "", "only entries newer than this duration (30m, 24h, 7d)")
	flags.BoolVar(&asJSON, "json", false, jsonFlagUsage)
	flags.BoolVar(&clear, "clear", false, "delete the error log")
	flags.IntVar(&limit, "limit", defaultErrorsLimit, "number of recent entries to print, newest first")
	return cmd
}

// runErrorsClear empties the log, reporting how many entries went away.
func runErrorsClear(cmd *cobra.Command) error {
	entries, err := errlog.Load()
	if err != nil {
		return failure(err)
	}
	if len(entries) == 0 {
		fmt.Fprintln(cmd.OutOrStdout(), "error log is already empty")
		return nil
	}
	if err := errlog.Clear(); err != nil {
		return failure(err)
	}
	fmt.Fprintf(cmd.OutOrStdout(), "cleared %d logged failures from %s\n", len(entries), errlog.Path())
	return nil
}

// printRecentErrors lists the newest entries, one per line, newest first.
func printRecentErrors(cmd *cobra.Command, entries []errlog.Entry, limit int, asJSON bool) error {
	if len(entries) == 0 {
		fmt.Fprintf(cmd.OutOrStdout(), "no failures logged yet (%s)\n", errlog.Path())
		return nil
	}
	shown := entries
	if limit > 0 && len(shown) > limit {
		shown = shown[len(shown)-limit:]
	}
	// Newest first: the file is append-order, so walk it backwards.
	ordered := make([]errlog.Entry, 0, len(shown))
	for i := len(shown) - 1; i >= 0; i-- {
		ordered = append(ordered, shown[i])
	}
	if asJSON {
		return writeJSON(cmd.OutOrStdout(), ordered)
	}
	rows := [][]string{{"time", "code", "class", "cmd", "server", "message"}}
	for _, e := range ordered {
		rows = append(rows, []string{e.Ts, strconv.Itoa(e.Code), e.Class, e.Cmd, e.Server, e.Err})
	}
	return writeRows(cmd.OutOrStdout(), rows)
}

// errorGroup is one (--top) row: a class+cmd+server combination and how often
// it fired.
type errorGroup struct {
	Count  int    `json:"count"`
	Class  string `json:"class"`
	Cmd    string `json:"cmd"`
	Server string `json:"server,omitempty"`
	Last   string `json:"last"`
}

// printErrorGroups aggregates entries by class, command and server, sorted by
// count descending (ties: most recent first).
func printErrorGroups(cmd *cobra.Command, entries []errlog.Entry, asJSON bool) error {
	if len(entries) == 0 {
		fmt.Fprintf(cmd.OutOrStdout(), "no failures logged yet (%s)\n", errlog.Path())
		return nil
	}
	groups := map[string]*errorGroup{}
	for _, e := range entries {
		key := e.Class + "\x00" + e.Cmd + "\x00" + e.Server
		g, ok := groups[key]
		if !ok {
			g = &errorGroup{Class: e.Class, Cmd: e.Cmd, Server: e.Server}
			groups[key] = g
		}
		g.Count++
		if e.Ts > g.Last {
			g.Last = e.Ts
		}
	}
	list := make([]errorGroup, 0, len(groups))
	for _, g := range groups {
		list = append(list, *g)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Count != list[j].Count {
			return list[i].Count > list[j].Count
		}
		if list[i].Last != list[j].Last {
			return list[i].Last > list[j].Last
		}
		return list[i].Class+list[i].Cmd+list[i].Server < list[j].Class+list[j].Cmd+list[j].Server
	})
	if asJSON {
		return writeJSON(cmd.OutOrStdout(), list)
	}
	rows := [][]string{{"count", "class", "cmd", "server", "last seen"}}
	for _, g := range list {
		rows = append(rows, []string{strconv.Itoa(g.Count), g.Class, g.Cmd, g.Server, g.Last})
	}
	return writeRows(cmd.OutOrStdout(), rows)
}

// filterSince keeps entries whose timestamp parses and is newer than now-w.
// Entries with an unparseable timestamp are dropped only when a --since filter
// is active; without a filter they still appear in the raw listing.
func filterSince(entries []errlog.Entry, now time.Time, w time.Duration) []errlog.Entry {
	cutoff := now.Add(-w)
	kept := make([]errlog.Entry, 0, len(entries))
	for _, e := range entries {
		ts, err := time.Parse(time.RFC3339, e.Ts)
		if err != nil {
			continue
		}
		if !ts.Before(cutoff) {
			kept = append(kept, e)
		}
	}
	return kept
}

// parseSince accepts Go durations plus a "d" (days) suffix, which
// time.ParseDuration does not have.
func parseSince(raw string) (time.Duration, error) {
	bad := fmt.Errorf("--since: %q is not a duration (use forms like 30m, 24h, 7d)", raw)
	if n, ok := strings.CutSuffix(raw, "d"); ok {
		days, err := strconv.Atoi(n)
		if err != nil || days <= 0 {
			return 0, bad
		}
		return time.Duration(days) * 24 * time.Hour, nil
	}
	w, err := time.ParseDuration(raw)
	if err != nil || w <= 0 {
		return 0, bad
	}
	return w, nil
}
