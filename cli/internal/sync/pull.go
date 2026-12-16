package sync

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"

	"github.com/coon/cli/internal/api"
	"github.com/coon/cli/internal/dotenv"
	"github.com/coon/cli/internal/project"
)

// PullOptions drives the one-off `coon sync --env X --app Y --out file` pull,
// which needs no .coon.<app> and ignores the environment's fileType.
type PullOptions struct {
	Ctx     context.Context
	Project *project.Config
	App     string
	Env     string
	Out     string
	Client  *api.Client
	Writer  io.Writer
}

// OneOffPull fetches one environment and writes it to opts.Out with the managed
// header and mode 0600. It prints `<app> → <out> (rev <n>)`; values never reach
// the terminal.
func OneOffPull(opts PullOptions) (Result, error) {
	if opts.Project == nil || opts.Client == nil {
		return Result{}, errors.New("pull: project and client are required")
	}
	if opts.App == "" || opts.Env == "" || opts.Out == "" {
		return Result{}, errors.New("pull: app, env and out are required")
	}
	r := newRunner(opts.Ctx, opts.Project, opts.Client, opts.Writer, nil)

	declaredApp, ok := opts.Project.App(opts.App)
	if !ok {
		return Result{}, fmt.Errorf("NOT_FOUND app %q is not declared in .coon", opts.App)
	}
	if _, ok := opts.Project.Environment(opts.Env); !ok {
		return Result{}, fmt.Errorf("NOT_FOUND environment %q is not declared in .coon", opts.Env)
	}

	proj, ok, err := r.projectSummary()
	if err != nil {
		return Result{}, err
	}
	if !ok {
		return Result{}, fmt.Errorf("NOT_FOUND project %q is not visible to this session", opts.Project.Project.Name)
	}
	appRef, ok := findApp(proj, declaredApp.ID)
	if !ok {
		return Result{}, fmt.Errorf("NOT_FOUND app %q is not visible in project %q", opts.App, proj.Name)
	}
	envRef, ok := findEnv(proj, opts.Env)
	if !ok {
		return Result{}, fmt.Errorf("NOT_FOUND environment %q is not visible in project %q", opts.Env, proj.Name)
	}

	env, err := r.client.EnvGet(r.ctx, r.project.Project.ID, appRef.ID, envRef.ID)
	if err != nil {
		if isForbidden(err) {
			return Result{}, &ForbiddenError{App: opts.App, Access: "read"}
		}
		return Result{}, err
	}

	// An existing file at the target path is never thrown away: a hand-written
	// file becomes local-only content, a coon-managed one keeps its local section.
	var local []string
	adopted := 0
	if existing, readErr := os.ReadFile(opts.Out); readErr == nil {
		if dotenv.IsManaged(string(existing)) {
			_, local, _ = dotenv.SplitLocal(string(existing))
		} else {
			local = dotenv.AdoptUnmanaged(string(existing))
			adopted = countNonBlank(local)
		}
	} else if !errors.Is(readErr, fs.ErrNotExist) {
		return Result{}, readErr
	}

	content := dotenv.Render(appRef.ID, envRef.Name, env.Revision, env.Values, local)
	if err := writeFileAtomic(opts.Out, []byte(content), generatedFileMode); err != nil {
		return Result{}, err
	}
	if adopted > 0 {
		r.warn("%s: kept %d existing line(s) under %q; nothing was uploaded — move keys above the marker and run `coon push` to share them",
			opts.App, adopted, dotenv.LocalMarkerLine)
	}
	r.print("%s → %s (rev %d)", opts.App, opts.Out, env.Revision)
	return Result{App: opts.App, File: opts.Out, Filename: opts.Out, Revision: env.Revision}, nil
}
