package sync

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/coon/cli/internal/api"
	"github.com/coon/cli/internal/dotenv"
	"github.com/coon/cli/internal/project"
)

// PushOptions drives one `coon push` run over the discovered app files.
type PushOptions struct {
	Ctx       context.Context
	Project   *project.Config
	AppFiles  []string
	EnvFilter string
	Force     bool
	Client    *api.Client
	Out       io.Writer
	Err       io.Writer
}

// Push uploads each target's generated file with its header revision as the CAS
// expectation. Local sections are never sent. A 409 writes the conflict file and
// continues; 401 aborts the run.
func Push(opts PushOptions) ([]Result, Code, error) {
	if opts.Project == nil || opts.Client == nil {
		return nil, CodeFailure, errors.New("push: project and client are required")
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
		return r.pushTarget(app, appRef, envRef, file, opts.Force)
	})
}

// pushTarget pushes one generated file: header check, managed-section parse, CAS
// put, then the header rewrite (or the conflict path).
func (r *runner) pushTarget(app *project.AppConfig, appRef api.AppRef, envRef api.EnvRef, file string, force bool) (Result, error) {
	dir := filepath.Dir(file)
	path := filepath.Join(dir, app.FileType)
	res := Result{App: app.App.Name, File: path, Filename: app.FileType}

	raw, err := os.ReadFile(path)
	if err != nil {
		return r.fail(app.App.Name, file, CodeFailure,
			fmt.Sprintf("%s; run `coon sync` first", err)), nil
	}

	appID, envName, rev, ok := dotenv.ParseHeader(string(raw))
	if !ok || !strings.EqualFold(appID, appRef.ID) || envName != app.Environment {
		return r.fail(app.App.Name, file, CodeFailure, notManagedMessage), nil
	}

	managed, _, _ := dotenv.SplitLocal(string(raw))
	values, err := dotenv.Parse(managed, func(key string) {
		r.warn("%s: duplicate key %s (last wins)", app.App.Name, key)
	})
	if err != nil {
		return r.fail(app.App.Name, file, CodeFailure, err.Error()), nil
	}

	write, err := r.client.EnvPut(r.ctx, r.project.Project.ID, appRef.ID, envRef.ID, api.EnvWriteInput{
		ExpectedRevision: rev,
		Values:           values,
		Force:            force,
	})
	if err != nil {
		switch {
		case isConflict(err):
			return r.pushConflict(app, appRef, envRef, path, rev, values)
		case codeFor(err) == CodeAuth:
			return res, err
		case isForbidden(err):
			return r.fail(app.App.Name, file, CodeForbidden, "no write scope (403)"), nil
		default:
			return r.fail(app.App.Name, file, codeFor(err), err.Error()), nil
		}
	}

	// Only the header line changes; the staged values and local section stay
	// byte for byte as the user left them.
	updated := replaceHeaderLine(string(raw), dotenv.HeaderLine(appRef.ID, envRef.Name, write.Revision))
	if err := writeFileAtomic(path, []byte(updated), generatedFileMode); err != nil {
		return r.fail(app.App.Name, file, CodeFailure, err.Error()), nil
	}
	r.print("%s → %s (rev %d)", app.App.Name, app.Environment, write.Revision)
	res.Revision = write.Revision
	return res, nil
}

// pushConflict handles a 409: with read access it records both sides in the
// conflict file; without it, it points the user at --force or an admin.
func (r *runner) pushConflict(app *project.AppConfig, appRef api.AppRef, envRef api.EnvRef, path string, rev int, values map[string]string) (Result, error) {
	res := Result{App: app.App.Name, File: path, Filename: app.FileType, Code: CodeConflict}

	remote, err := r.client.EnvGet(r.ctx, r.project.Project.ID, appRef.ID, envRef.ID)
	if err != nil {
		if codeFor(err) == CodeAuth {
			return res, err
		}
		if isForbidden(err) {
			r.conflict("%s diverged; you lack read access — use 'coon push --force' to overwrite, or ask an admin", app.App.Name)
			return res, nil
		}
		r.problem("%s: %v", app.App.Name, err)
		res.Code = codeFor(err)
		return res, nil
	}

	conflictRaw := dotenv.RenderConflict(appRef.ID, envRef.Name, rev, values, remote.Revision, remote.Values)
	if err := writeFileAtomic(conflictPath(filepath.Dir(path), app.App.Name), []byte(conflictRaw), generatedFileMode); err != nil {
		r.problem("%s: %v", app.App.Name, err)
		res.Code = CodeFailure
		return res, nil
	}
	r.conflict("%s diverged — resolve with: coon resolve %s", app.App.Name, app.App.Name)
	return res, nil
}

// replaceHeaderLine swaps raw's first line for header, preserving the line's
// terminator style and every byte after it.
func replaceHeaderLine(raw, header string) string {
	idx := strings.IndexByte(raw, '\n')
	if idx < 0 {
		return header + "\n"
	}
	ending := "\n"
	if idx > 0 && raw[idx-1] == '\r' {
		ending = "\r\n"
	}
	return header + ending + raw[idx+1:]
}
