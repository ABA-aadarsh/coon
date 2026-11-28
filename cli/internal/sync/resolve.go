package sync

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/coon/cli/internal/api"
	"github.com/coon/cli/internal/dotenv"
	"github.com/coon/cli/internal/project"
)

// ResolveOptions drives `coon resolve <app>`. Dir is the directory holding the
// app file and its conflict file (empty means "."). Take is "local" or
// "remote"; Manual marks the hand-merged mode, where the user has already
// edited the conflict file and Take must be empty.
type ResolveOptions struct {
	Ctx     context.Context
	Project *project.Config
	App     string
	Dir     string
	Take    string
	Manual  bool
	Client  *api.Client
	Out     io.Writer
	Err     io.Writer
}

// Resolve applies one side of a conflict file (or the user's hand-merged file in
// manual mode), pushes it with the remote revision as the CAS expectation, and
// rewrites the generated env file with the new header revision. The generated
// file's local section is preserved untouched; the conflict file is deleted on
// success.
//
// Failures come back as typed errors so the CLI can map exit codes: a lost CAS
// is a *ConflictError (exit 4) and a missing scope is a *ForbiddenError (exit 3).
func Resolve(opts ResolveOptions) (Result, error) {
	if opts.Project == nil || opts.Client == nil {
		return Result{}, errors.New("resolve: project and client are required")
	}
	if opts.Manual == (opts.Take != "") {
		return Result{}, errors.New("resolve: choose either --take local|remote or --manual")
	}
	if opts.Take != "" && opts.Take != "local" && opts.Take != "remote" {
		return Result{}, fmt.Errorf("resolve: unknown side %q (use local or remote)", opts.Take)
	}
	dir := opts.Dir
	if dir == "" {
		dir = "."
	}
	r := newRunner(opts.Ctx, opts.Project, opts.Client, opts.Out, opts.Err)

	appFile := filepath.Join(dir, project.AppFileName(opts.App))
	app, err := project.LoadApp(appFile)
	if err != nil {
		return Result{}, err
	}
	if err := project.ValidateAppFileAt(appFile, app, opts.Project); err != nil {
		return Result{}, err
	}

	proj, ok, err := r.projectSummary()
	if err != nil {
		return Result{}, err
	}
	if !ok {
		return Result{}, fmt.Errorf("NOT_FOUND project %q is not visible to this session", opts.Project.Project.Name)
	}
	appRef, ok := findApp(proj, app.App.ID)
	if !ok {
		return Result{}, fmt.Errorf("NOT_FOUND app %q is not visible in project %q", app.App.Name, proj.Name)
	}
	envRef, ok := findEnv(proj, app.Environment)
	if !ok {
		return Result{}, fmt.Errorf("NOT_FOUND environment %q is not visible in project %q", app.Environment, proj.Name)
	}

	conflictFile := conflictPath(dir, opts.App)
	raw, err := os.ReadFile(conflictFile)
	if err != nil {
		return Result{}, fmt.Errorf("no conflict file for %s (%s): %v", opts.App, conflictFile, err)
	}

	values, expected, err := r.resolveValues(opts, string(raw), appRef, envRef)
	if err != nil {
		return Result{}, err
	}

	write, err := r.client.EnvPut(r.ctx, r.project.Project.ID, appRef.ID, envRef.ID, api.EnvWriteInput{
		ExpectedRevision: expected,
		Values:           values,
	})
	if err != nil {
		switch {
		case isConflict(err):
			return r.resolveConflictAgain(opts.App, app, appRef, envRef, dir, expected, values)
		case isForbidden(err):
			return Result{}, &ForbiddenError{App: opts.App, Access: "write"}
		default:
			return Result{}, err
		}
	}

	// Managed section only: the local section (with its shadow comments as last
	// synced) survives untouched, and the next sync refreshes it.
	generatedPath := filepath.Join(dir, app.FileType)
	var local []string
	if existing, readErr := os.ReadFile(generatedPath); readErr == nil {
		_, local, _ = dotenv.SplitLocal(string(existing))
	}
	content := dotenv.Render(appRef.ID, envRef.Name, write.Revision, values, local)
	if err := writeFileAtomic(generatedPath, []byte(content), generatedFileMode); err != nil {
		return Result{}, err
	}
	if err := os.Remove(conflictFile); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return Result{}, fmt.Errorf("remove %s: %w", conflictFile, err)
	}

	r.print("%s → %s (rev %d)", opts.App, app.FileType, write.Revision)
	return Result{App: opts.App, File: generatedPath, Filename: app.FileType, Revision: write.Revision}, nil
}

// resolveValues chooses the values to push and the revision to expect.
//
// The take modes read both sides and the remote revision from the conflict
// file. Manual mode first proves the markers are gone, then parses the merged
// file and reads the current server revision, because the marker lines (which
// carried the revisions) are exactly what the user removed.
func (r *runner) resolveValues(opts ResolveOptions, raw string, appRef api.AppRef, envRef api.EnvRef) (map[string]string, int, error) {
	if !opts.Manual {
		conflict, err := dotenv.ParseConflict(raw)
		if err != nil {
			return nil, 0, err
		}
		if opts.Take == "remote" {
			return conflict.Remote, conflict.RemoteRev, nil
		}
		return conflict.Local, conflict.RemoteRev, nil
	}

	if _, err := dotenv.DetectUnresolvedMarkers(raw); err != nil {
		return nil, 0, err
	}
	values, err := dotenv.Parse(raw, func(key string) {
		r.warn("%s: duplicate key %s (last wins)", opts.App, key)
	})
	if err != nil {
		return nil, 0, err
	}
	current, err := r.client.EnvGet(r.ctx, r.project.Project.ID, appRef.ID, envRef.ID)
	if err != nil {
		if isForbidden(err) {
			return nil, 0, &ForbiddenError{App: opts.App, Access: "read"}
		}
		return nil, 0, err
	}
	return values, current.Revision, nil
}

// resolveConflictAgain rewrites the conflict file with the server's fresh state
// after a lost CAS race and reports exit 4 through a *ConflictError.
func (r *runner) resolveConflictAgain(appName string, app *project.AppConfig, appRef api.AppRef, envRef api.EnvRef, dir string, localRev int, values map[string]string) (Result, error) {
	remote, err := r.client.EnvGet(r.ctx, r.project.Project.ID, appRef.ID, envRef.ID)
	if err != nil {
		if isForbidden(err) {
			return Result{}, &ConflictError{Message: fmt.Sprintf(
				"%s diverged; you lack read access — use 'coon push --force' to overwrite, or ask an admin", appName)}
		}
		return Result{}, err
	}
	conflictRaw := dotenv.RenderConflict(appRef.ID, envRef.Name, localRev, values, remote.Revision, remote.Values)
	if err := writeFileAtomic(conflictPath(dir, appName), []byte(conflictRaw), generatedFileMode); err != nil {
		return Result{}, err
	}
	return Result{}, &ConflictError{Message: fmt.Sprintf(
		"%s diverged — resolve with: coon resolve %s", appName, appName)}
}
