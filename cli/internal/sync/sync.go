// Package sync orchestrates the env-file workflows from
// plans/10-sync-push-resolve.md: regenerate generated files from the server
// (Sync), upload staged edits with revision CAS (Push), settle a diverged push
// (Resolve) and pull one environment to an explicit file (OneOffPull).
//
// The package owns the per-target output lines and resolves the highest exit
// code of a multi-target run; the cobra commands in internal/cli stay thin. Env
// values never reach stdout or stderr — only file names, revisions and key
// names do.
package sync

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/coon/cli/internal/api"
	"github.com/coon/cli/internal/dotenv"
	"github.com/coon/cli/internal/project"
)

// Code mirrors the stable CLI exit contract (plans/07-cli-overview.md).
// internal/cli owns the canonical constants, but cli imports sync, not the
// other way round, so multi-target runs resolve their highest code here and the
// command layer converts.
type Code int

const (
	// CodeOK means every target succeeded.
	CodeOK Code = 0
	// CodeFailure means a config, usage or internal error.
	CodeFailure Code = 1
	// CodeAuth means the session is missing or expired.
	CodeAuth Code = 2
	// CodeForbidden means a target lacked read or write scope.
	CodeForbidden Code = 3
	// CodeConflict means the server rejected a write by revision CAS.
	CodeConflict Code = 4
	// CodeNetwork means the server was unreachable or errored.
	CodeNetwork Code = 5
)

// generatedFileMode is the spec-locked mode for generated env files.
const generatedFileMode fs.FileMode = 0o600

// notManagedMessage is the spec-locked rejection for a file push cannot own.
const notManagedMessage = "not a coon-managed file (missing header); push only supports coon-generated files"

// ConflictError reports a diverged push or a resolve that lost the CAS race
// again. The CLI maps it to exit 4.
type ConflictError struct {
	// Message is the human line without the "conflict: " prefix.
	Message string
}

// Error renders "conflict: <message>".
func (e *ConflictError) Error() string { return "conflict: " + e.Message }

// ForbiddenError reports a missing read or write scope on one target. The CLI
// maps it to exit 3.
type ForbiddenError struct {
	// App is the app name the scope was checked for.
	App string
	// Access is "read" or "write".
	Access string
}

// Error renders "<app>: no <access> scope (403)".
func (e *ForbiddenError) Error() string {
	return fmt.Sprintf("%s: no %s scope (403)", e.App, e.Access)
}

// Result is one target's outcome.
type Result struct {
	// App is the app name.
	App string
	// File is the path of the generated env file.
	File string
	// Filename is the short name printed to the user.
	Filename string
	// Revision is the revision the file is now at.
	Revision int
	// Unchanged reports a sync that found the file already current.
	Unchanged bool
	// Code is the exit code this target contributed (CodeOK on success).
	Code Code
}

// SyncOptions drives one `coon sync` run. AppFiles is the discovery result
// (project.ListAppFiles, already narrowed by --all and the cwd subtree);
// EnvFilter drops targets whose environment does not match. Ctx, Out and Err
// may be nil.
type SyncOptions struct {
	Ctx        context.Context
	Project    *project.Config
	AppFiles   []string
	EnvFilter  string
	ForceRegen bool
	Client     *api.Client
	Out        io.Writer
	Err        io.Writer
}

// runner carries the shared per-run plumbing so each target path stays small.
type runner struct {
	ctx     context.Context
	project *project.Config
	client  *api.Client
	out     io.Writer
	errOut  io.Writer
}

// newRunner normalizes the run inputs: nil context and writers become harmless
// defaults instead of panics.
func newRunner(ctx context.Context, proj *project.Config, client *api.Client, out, errOut io.Writer) *runner {
	if ctx == nil {
		ctx = context.Background()
	}
	if out == nil {
		out = io.Discard
	}
	if errOut == nil {
		errOut = io.Discard
	}
	return &runner{ctx: ctx, project: proj, client: client, out: out, errOut: errOut}
}

// print writes one success line to the command's stdout.
func (r *runner) print(format string, args ...any) { fmt.Fprintf(r.out, format+"\n", args...) }

// warn writes one "warning: ..." line to stderr.
func (r *runner) warn(format string, args ...any) {
	fmt.Fprintf(r.errOut, "warning: "+format+"\n", args...)
}

// problem writes one "error: ..." line to stderr.
func (r *runner) problem(format string, args ...any) {
	fmt.Fprintf(r.errOut, "error: "+format+"\n", args...)
}

// conflict writes one "conflict: ..." line to stderr, matching plans/10's push
// conflict output exactly.
func (r *runner) conflict(format string, args ...any) {
	fmt.Fprintf(r.errOut, "conflict: "+format+"\n", args...)
}

// targetFunc is the per-file work eachApp hands a validated target to.
type targetFunc func(app *project.AppConfig, name, file string) (Result, error)

// Sync regenerates every target's env file from the server, preserving each
// file's local section. It never aborts on a per-target failure: it prints one
// line per target and returns the highest exit code. An auth failure (401) is
// the exception — it aborts the run because no target can succeed.
func Sync(opts SyncOptions) ([]Result, Code, error) {
	if opts.Project == nil || opts.Client == nil {
		return nil, CodeFailure, errors.New("sync: project and client are required")
	}
	if len(opts.AppFiles) == 0 {
		return nil, CodeFailure, errors.New("no .coon.<app> files found")
	}
	r := newRunner(opts.Ctx, opts.Project, opts.Client, opts.Out, opts.Err)

	proj, ok, err := r.projectSummary()
	if err != nil {
		return nil, codeFor(err), err
	}
	if !ok {
		return r.notFoundTargets(opts.AppFiles, opts.EnvFilter,
			fmt.Sprintf("NOT_FOUND project %q is not visible to this session", opts.Project.Project.Name))
	}

	return r.eachApp(opts.AppFiles, opts.EnvFilter, func(app *project.AppConfig, name, file string) (Result, error) {
		appRef, found := findApp(proj, app.App.ID)
		if !found {
			return r.fail(name, file, CodeFailure, fmt.Sprintf(
				"NOT_FOUND app %q is not visible in project %q", app.App.Name, proj.Name)), nil
		}
		envRef, found := findEnv(proj, app.Environment)
		if !found {
			return r.fail(name, file, CodeFailure, fmt.Sprintf(
				"NOT_FOUND environment %q is not visible in project %q", app.Environment, proj.Name)), nil
		}
		return r.syncTarget(app, appRef, envRef, file, opts.ForceRegen)
	})
}

// eachApp walks the discovered app files: parse, apply the env filter, validate
// against the project, then run fn. A bad file or a filtered-out target never
// stops the run.
func (r *runner) eachApp(files []string, envFilter string, fn targetFunc) ([]Result, Code, error) {
	var results []Result
	best := CodeOK
	matched := 0

	for _, file := range files {
		name, ok := project.AppNameFromPath(file)
		if !ok {
			continue
		}
		app, err := project.LoadApp(file)
		if err != nil {
			res := r.fail(name, file, CodeFailure, err.Error())
			results = append(results, res)
			best = higher(best, res.Code)
			continue
		}
		if envFilter != "" && app.Environment != envFilter {
			continue
		}
		matched++
		if err := project.ValidateAppFileAt(file, app, r.project); err != nil {
			res := r.fail(name, file, CodeFailure, err.Error())
			results = append(results, res)
			best = higher(best, res.Code)
			continue
		}

		res, err := fn(app, name, file)
		if err != nil {
			return results, codeFor(err), err
		}
		results = append(results, res)
		best = higher(best, res.Code)
	}

	if matched == 0 && envFilter != "" {
		return results, CodeFailure, fmt.Errorf("no .coon.<app> files match --env %s", envFilter)
	}
	return results, best, nil
}

// notFoundTargets reports one NOT_FOUND line per target when the project itself
// is invisible to the session, honoring the env filter.
func (r *runner) notFoundTargets(files []string, envFilter, msg string) ([]Result, Code, error) {
	var results []Result
	for _, file := range files {
		name, ok := project.AppNameFromPath(file)
		if !ok {
			continue
		}
		if envFilter != "" {
			if app, err := project.LoadApp(file); err == nil && app.Environment != envFilter {
				continue
			}
		}
		results = append(results, r.fail(name, file, CodeFailure, msg))
	}
	if len(results) == 0 {
		return nil, CodeFailure, errors.New("no .coon.<app> files found")
	}
	return results, CodeFailure, nil
}

// syncTarget fetches one environment and writes its generated file, keeping the
// existing local section. The returned error is only for auth failures.
func (r *runner) syncTarget(app *project.AppConfig, appRef api.AppRef, envRef api.EnvRef, file string, forceRegen bool) (Result, error) {
	dir := filepath.Dir(file)
	path := filepath.Join(dir, app.FileType)
	res := Result{App: app.App.Name, File: path, Filename: app.FileType}

	if _, statErr := os.Stat(conflictPath(dir, app.App.Name)); statErr == nil {
		r.warn("%s has an unresolved conflict file; edits staged there are not reflected in this sync", app.App.Name)
	}

	env, err := r.client.EnvGet(r.ctx, r.project.Project.ID, appRef.ID, envRef.ID)
	if err != nil {
		if codeFor(err) == CodeAuth {
			return res, err
		}
		if isForbidden(err) {
			r.problem("%s: no read scope (403)", app.App.Name)
			res.Code = CodeForbidden
			return res, nil
		}
		r.problem("%s: %v", app.App.Name, err)
		res.Code = codeFor(err)
		return res, nil
	}

	existing, readErr := os.ReadFile(path)
	haveFile := readErr == nil
	if readErr != nil && !errors.Is(readErr, fs.ErrNotExist) {
		r.problem("%s: %v", app.App.Name, readErr)
		res.Code = CodeFailure
		return res, nil
	}
	var local []string
	adopted := 0
	if haveFile {
		if dotenv.IsManaged(string(existing)) {
			_, local, _ = dotenv.SplitLocal(string(existing))
		} else {
			// First sync over a hand-written file: keep every line, but as
			// local-only content. Nothing is uploaded without an explicit push.
			local = dotenv.AdoptUnmanaged(string(existing))
			adopted = countNonBlank(local)
		}
	}

	managed, localLines, shadowed := buildLocalSection(env.Values, local, env.Revision)
	if len(shadowed) > 0 {
		r.warn("%s: %d local key(s) shadow server keys: %s", app.App.Name, len(shadowed), strings.Join(shadowed, ", "))
	}
	content := dotenv.Render(appRef.ID, envRef.Name, env.Revision, managed, localLines)

	res.Revision = env.Revision
	if haveFile && string(existing) == content && !forceRegen {
		res.Unchanged = true
		r.print("%s → %s (rev %d, unchanged)", res.App, res.Filename, env.Revision)
		return res, nil
	}
	if err := writeFileAtomic(path, []byte(content), generatedFileMode); err != nil {
		r.problem("%s: %v", app.App.Name, err)
		res.Code = CodeFailure
		return res, nil
	}
	if adopted > 0 {
		r.warn("%s: kept %d existing line(s) under %q; nothing was uploaded — move keys above the marker and run `coon push` to share them",
			app.App.Name, adopted, dotenv.LocalMarkerLine)
	}
	r.print("%s → %s (rev %d)", res.App, res.Filename, env.Revision)
	return res, nil
}

// countNonBlank counts the meaningful lines of an adopted local section, for
// the first-sync warning.
func countNonBlank(lines []string) int {
	n := 0
	for _, line := range lines {
		if strings.TrimSpace(line) != "" {
			n++
		}
	}
	return n
}

// buildLocalSection returns the managed values (server keys minus shadowed
// ones), the local lines with freshly generated shadow comments, and the sorted
// shadowed key list. Existing shadow comments are metadata and always dropped;
// local lines themselves are kept byte for byte.
func buildLocalSection(server map[string]string, local []string, rev int) (managed map[string]string, lines, shadowed []string) {
	managed = make(map[string]string, len(server))
	for key, value := range server {
		managed[key] = value
	}

	seen := make(map[string]bool)
	for _, line := range local {
		if dotenv.IsShadowComment(line) {
			continue
		}
		if key, ok := dotenv.LineKey(line); ok {
			if value, shadows := server[key]; shadows {
				lines = append(lines, dotenv.BuildShadowComment(key, dotenv.SerializeValue(value), rev))
				delete(managed, key)
				if !seen[key] {
					seen[key] = true
					shadowed = append(shadowed, key)
				}
			}
		}
		lines = append(lines, line)
	}
	sort.Strings(shadowed)
	return managed, lines, shadowed
}

// fail reports one per-target problem and records its exit code.
func (r *runner) fail(app, file string, code Code, msg string) Result {
	r.problem("%s: %s", app, msg)
	return Result{App: app, File: file, Filename: filenameOf(file), Code: code}
}

// filenameOf returns the short name of an app file: ".coon.<app>".
func filenameOf(file string) string { return filepath.Base(file) }

// conflictPath returns the conflict file that sits next to an app file.
func conflictPath(dir, app string) string {
	return filepath.Join(dir, project.AppFileName(app)+project.ConflictSuffix)
}

// projectSummary resolves the project's server-side summary, which names every
// app and environment id a target needs.
func (r *runner) projectSummary() (api.ProjectSummary, bool, error) {
	list, err := r.client.ProjectsList(r.ctx)
	if err != nil {
		return api.ProjectSummary{}, false, err
	}
	proj, ok := findProject(list, r.project.Project.ID)
	return proj, ok, nil
}

// findProject matches a project by id.
func findProject(list api.ProjectsListResponse, id string) (api.ProjectSummary, bool) {
	for _, p := range list.Projects {
		if strings.EqualFold(p.ID, id) {
			return p, true
		}
	}
	return api.ProjectSummary{}, false
}

// findApp matches an app by id inside a project summary.
func findApp(proj api.ProjectSummary, id string) (api.AppRef, bool) {
	for _, app := range proj.Apps {
		if strings.EqualFold(app.ID, id) {
			return app, true
		}
	}
	return api.AppRef{}, false
}

// findEnv matches an environment by name inside a project summary.
func findEnv(proj api.ProjectSummary, name string) (api.EnvRef, bool) {
	for _, env := range proj.Environments {
		if strings.EqualFold(env.Name, name) {
			return env, true
		}
	}
	return api.EnvRef{}, false
}

// higher returns the larger of two exit codes.
func higher(a, b Code) Code {
	if b > a {
		return b
	}
	return a
}

// codeFor maps err to the exit code the contract assigns it. It mirrors
// internal/cli.ExitCodeFor, which cannot be reused here without an import cycle.
func codeFor(err error) Code {
	var unauthorized *api.UnauthorizedError
	if errors.As(err, &unauthorized) {
		return CodeAuth
	}
	var apiErr *api.Error
	if errors.As(err, &apiErr) {
		switch apiErr.Code {
		case "UNAUTHORIZED":
			return CodeAuth
		case "FORBIDDEN", "SLOT_NOT_FOUND", "ACCOUNT_MISMATCH":
			return CodeForbidden
		case "CONFLICT":
			return CodeConflict
		case "SERVER_ERROR":
			return CodeNetwork
		}
		switch status := apiErr.StatusCode(); {
		case status == http.StatusUnauthorized:
			return CodeAuth
		case status == http.StatusForbidden:
			return CodeForbidden
		case status == http.StatusConflict:
			return CodeConflict
		case status >= http.StatusInternalServerError:
			return CodeNetwork
		default:
			return CodeFailure
		}
	}

	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return CodeNetwork
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return CodeNetwork
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return CodeNetwork
	}
	return CodeFailure
}

// isForbidden reports a 403 from the server.
func isForbidden(err error) bool {
	var apiErr *api.Error
	return errors.As(err, &apiErr) && apiErr.StatusCode() == http.StatusForbidden
}

// isConflict reports a 409 from the server.
func isConflict(err error) bool {
	var apiErr *api.Error
	return errors.As(err, &apiErr) && apiErr.StatusCode() == http.StatusConflict
}

// writeFileAtomic writes data through a same-directory temp file and a rename,
// so a crash never leaves a partial env or conflict file on disk. Mode is
// applied on unix; Windows has no POSIX modes.
func writeFileAtomic(path string, data []byte, mode fs.FileMode) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".coon-tmp-*")
	if err != nil {
		return fmt.Errorf("create temp file in %s: %w", dir, err)
	}
	tmp := f.Name()
	// Removes the temp file on any early return; a no-op after the rename.
	defer func() { _ = os.Remove(tmp) }()

	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return fmt.Errorf("write %s: %w", tmp, err)
	}
	if err := f.Chmod(mode); err != nil && runtime.GOOS != "windows" {
		_ = f.Close()
		return fmt.Errorf("chmod %s: %w", tmp, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("rename %s to %s: %w", tmp, path, err)
	}
	return nil
}
