package cli

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/coon/cli/internal/api"
	"github.com/coon/cli/internal/project"
	"github.com/coon/cli/internal/sync"
)

// envTarget prepares what every env command needs: the project root (discovered
// from dir), its validated .coon, the resolved server, a live session and an
// authenticated client. Server resolution keeps the spec-locked order from
// plans/08-cli-config.md.
func envTarget(cmd *cobra.Command, dir string) (string, *project.Config, *api.Client, error) {
	root, err := project.Discover(dir)
	if err != nil {
		return "", nil, nil, err
	}
	cfg, err := project.Load(filepath.Join(root, project.FileName))
	if err != nil {
		return "", nil, nil, err
	}
	srv, err := resolveServer(cmd)
	if err != nil {
		return "", nil, nil, err
	}
	sess, err := loadValidSession(srv.Name)
	if err != nil {
		return "", nil, nil, err
	}
	client := newAPIClient(cmd, srv.URL)
	client.Token = sess.Token
	// plans/07-cli-overview.md: compatibility is checked at sync/push start, so a
	// server speaking another apiVersion fails with exit 5 before any data call.
	if _, err := client.GetConfig(cmd.Context()); err != nil {
		return "", nil, nil, err
	}
	return root, cfg, client, nil
}

// sessionFailure turns a 401 into the spec-locked exit-2 hint; every other error
// keeps the standard envelope formatting and mapped code.
func sessionFailure(err error) error {
	var unauthorized *api.UnauthorizedError
	if errors.As(err, &unauthorized) {
		return WithExitCode(ExitAuth, errors.New("session expired — run: coon login"))
	}
	return failure(err)
}

// targetOutcome converts a multi-target run's highest code into main's single
// error line. The per-target lines already went to stderr, so the remaining
// message only summarizes what happened.
func targetOutcome(results []sync.Result, code sync.Code) error {
	if code == sync.CodeOK {
		return nil
	}
	failed := 0
	for _, res := range results {
		if res.Code != sync.CodeOK {
			failed++
		}
	}
	return WithExitCode(ExitCode(code), fmt.Errorf("%d of %d targets failed", failed, len(results)))
}

// jsonSummary is the `--json` payload of `coon sync` and `coon push`
// (plans/07-cli-overview.md asks for a JSON summary but leaves the fields open;
// this shape is the conservative choice recorded in the worker report). It
// carries one entry per target in walk order and never any env value.
type jsonSummary struct {
	Targets []jsonTarget `json:"targets"`
}

// jsonTarget is one target's machine-readable outcome. Revision is null until a
// document exists; Error is null unless Status is "error".
type jsonTarget struct {
	App         string           `json:"app"`
	File        string           `json:"file"`
	Environment string           `json:"environment"`
	Revision    *int             `json:"revision"`
	Status      string           `json:"status"`
	Error       *jsonTargetError `json:"error"`
}

// jsonTargetError mirrors the server envelope vocabulary for one target.
type jsonTargetError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// jsonRun carries the --json plumbing: human success lines are suppressed from
// stdout (the summary replaces them) while stderr keeps its diagnostics and a
// copy is tapped for the per-target error messages.
type jsonRun struct {
	enabled bool
	out     io.Writer
	err     io.Writer
	tap     *bytes.Buffer
}

// newJSONRun wires the command's streams for one run. Without --json every
// stream passes straight through, so the human output is untouched.
func newJSONRun(cmd *cobra.Command, enabled bool) *jsonRun {
	run := &jsonRun{enabled: enabled, out: cmd.OutOrStdout(), err: cmd.ErrOrStderr()}
	if enabled {
		run.tap = &bytes.Buffer{}
		run.out = io.Discard
		run.err = io.MultiWriter(cmd.ErrOrStderr(), run.tap)
	}
	return run
}

// print writes the summary when --json is on; it is a no-op otherwise.
func (r *jsonRun) print(cmd *cobra.Command, results []sync.Result, envs map[string]string) error {
	if !r.enabled {
		return nil
	}
	return writeJSON(cmd.OutOrStdout(), summarize(results, envs, r.tap.String()))
}

// summarize maps the run's results onto the JSON shape.
func summarize(results []sync.Result, envs map[string]string, errText string) jsonSummary {
	out := jsonSummary{Targets: make([]jsonTarget, 0, len(results))}
	for _, res := range results {
		target := jsonTarget{
			App:         res.App,
			File:        res.Filename,
			Environment: envs[res.App],
			Status:      targetStatus(res),
		}
		if res.Revision > 0 {
			rev := res.Revision
			target.Revision = &rev
		}
		if res.Code != sync.CodeOK {
			target.Error = &jsonTargetError{
				Code:    targetErrorCode(res.Code),
				Message: targetMessage(errText, res.App),
			}
		}
		out.Targets = append(out.Targets, target)
	}
	return out
}

// targetStatus is "ok", "unchanged" or "error" for one result.
func targetStatus(res sync.Result) string {
	switch {
	case res.Code != sync.CodeOK:
		return "error"
	case res.Unchanged:
		return "unchanged"
	default:
		return "ok"
	}
}

// targetErrorCode names a failed target's exit class with the server's envelope
// vocabulary, so scripts see the same codes on both sides of the wire.
func targetErrorCode(code sync.Code) string {
	switch code {
	case sync.CodeAuth:
		return "UNAUTHORIZED"
	case sync.CodeForbidden:
		return "FORBIDDEN"
	case sync.CodeConflict:
		return "CONFLICT"
	case sync.CodeNetwork:
		return "SERVER_ERROR"
	default:
		return "FAILURE"
	}
}

// targetMessage recovers the per-target error line the sync package wrote to
// stderr ("error: <app>: ..." or "conflict: <app> ..."), stripped of its prefix.
func targetMessage(errText, app string) string {
	for _, line := range strings.Split(errText, "\n") {
		line = strings.TrimRight(line, "\r")
		for _, prefix := range []string{"error: ", "conflict: "} {
			rest, ok := strings.CutPrefix(line, prefix)
			if !ok {
				continue
			}
			for _, sep := range []string{app + ": ", app + " "} {
				if message, ok := strings.CutPrefix(rest, sep); ok {
					return message
				}
			}
		}
	}
	return ""
}

// targetEnvironments maps each discovered app file's app name to its declared
// environment, so the JSON summary can name it.
func targetEnvironments(files []string) map[string]string {
	envs := make(map[string]string, len(files))
	for _, file := range files {
		name, ok := project.AppNameFromPath(file)
		if !ok {
			continue
		}
		app, err := project.LoadApp(file)
		if err != nil {
			continue
		}
		envs[name] = app.Environment
	}
	return envs
}

// newSyncCmd builds `coon sync`: regenerate every target's env file from the
// server, or pull one environment to an explicit file (--app with --out).
func newSyncCmd() *cobra.Command {
	var (
		envName    string
		all        bool
		forceRegen bool
		appName    string
		out        string
		asJSON     bool
	)
	cmd := &cobra.Command{
		Use:   "sync",
		Short: "Generate env files from the server",
		Long: "Regenerate every .coon.<app> target's env file from the server,\n" +
			"preserving local-only sections. With --app and --out it instead pulls\n" +
			"one environment to an explicit file (no .coon.<app> needed).",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runSync(cmd, envName, appName, out, all, forceRegen, asJSON)
		},
	}
	flags := cmd.Flags()
	flags.StringVar(&envName, "env", "", "only targets for this environment")
	flags.BoolVar(&all, "all", false, "discover .coon.<app> files across the whole project root")
	flags.BoolVar(&forceRegen, "force-regen", false, "rewrite files even when the content is unchanged")
	flags.StringVar(&appName, "app", "", "pull one app to --out instead of regenerating targets")
	flags.StringVar(&out, "out", "", "file written by the --app pull (mode 0600)")
	flags.BoolVar(&asJSON, "json", false, "print a JSON summary instead of human text")
	return cmd
}

// runSync executes one sync: a one-off pull when --app is set, otherwise the
// multi-target regeneration.
func runSync(cmd *cobra.Command, envName, appName, out string, all, forceRegen, asJSON bool) error {
	if (appName == "") != (out == "") {
		return failure(errors.New("--app and --out must be used together (coon sync --env prod --app api --out .env.prod)"))
	}
	if appName != "" && envName == "" {
		return failure(errors.New("--env is required with --app"))
	}

	root, cfg, client, err := envTarget(cmd, ".")
	if err != nil {
		return failure(err)
	}
	run := newJSONRun(cmd, asJSON)

	if appName != "" {
		res, err := sync.OneOffPull(sync.PullOptions{
			Ctx:     cmd.Context(),
			Project: cfg,
			App:     appName,
			Env:     envName,
			Out:     out,
			Client:  client,
			Writer:  run.out,
		})
		if err != nil {
			return syncFailure(err)
		}
		if err := run.print(cmd, []sync.Result{res}, map[string]string{appName: envName}); err != nil {
			return failure(err)
		}
		return nil
	}

	files, err := project.ListAppFiles(root, ".", all)
	if err != nil {
		return failure(err)
	}
	results, code, err := sync.Sync(sync.SyncOptions{
		Ctx:        cmd.Context(),
		Project:    cfg,
		AppFiles:   files,
		EnvFilter:  envName,
		ForceRegen: forceRegen,
		Client:     client,
		Out:        run.out,
		Err:        run.err,
	})
	if err != nil {
		return syncFailure(err)
	}
	if err := run.print(cmd, results, targetEnvironments(files)); err != nil {
		return failure(err)
	}
	return targetOutcome(results, code)
}

// newPushCmd builds `coon push`: upload staged edits from the generated files.
func newPushCmd() *cobra.Command {
	var (
		envName string
		force   bool
		asJSON  bool
	)
	cmd := &cobra.Command{
		Use:   "push",
		Short: "Upload staged env-file edits with revision safety",
		Long: "Push the generated files' managed sections to the server. Local-only\n" +
			"keys are never uploaded; a diverged file is recorded in a conflict file\n" +
			"for `coon resolve`.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runPush(cmd, envName, force, asJSON)
		},
	}
	flags := cmd.Flags()
	flags.StringVar(&envName, "env", "", "only targets for this environment")
	flags.BoolVar(&force, "force", false, "skip the revision check (still requires a coon-managed file)")
	flags.BoolVar(&asJSON, "json", false, "print a JSON summary instead of human text")
	return cmd
}

// runPush executes one push run over the discovered targets.
func runPush(cmd *cobra.Command, envName string, force, asJSON bool) error {
	root, cfg, client, err := envTarget(cmd, ".")
	if err != nil {
		return failure(err)
	}
	files, err := project.ListAppFiles(root, ".", false)
	if err != nil {
		return failure(err)
	}
	run := newJSONRun(cmd, asJSON)
	results, code, err := sync.Push(sync.PushOptions{
		Ctx:       cmd.Context(),
		Project:   cfg,
		AppFiles:  files,
		EnvFilter: envName,
		Force:     force,
		Client:    client,
		Out:       run.out,
		Err:       run.err,
	})
	if err != nil {
		return syncFailure(err)
	}
	if err := run.print(cmd, results, targetEnvironments(files)); err != nil {
		return failure(err)
	}
	return targetOutcome(results, code)
}

// newResolveCmd builds `coon resolve <app>`: settle one conflict file.
func newResolveCmd() *cobra.Command {
	var (
		take   string
		manual bool
		dir    string
	)
	cmd := &cobra.Command{
		Use:   "resolve <app>",
		Short: "Settle a diverged push recorded in a conflict file",
		Long: "Push one side of .coon.<app>.conflict-resolve (--take local|remote) or a\n" +
			"hand-merged file with the markers removed (--manual), then rewrite the\n" +
			"generated env file and delete the conflict file.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runResolve(cmd, args[0], take, manual, dir)
		},
	}
	flags := cmd.Flags()
	flags.StringVar(&take, "take", "", "apply this side of the conflict (local or remote)")
	flags.BoolVar(&manual, "manual", false, "push the conflict file as hand-merged (markers must be removed)")
	flags.StringVar(&dir, "path", "", "directory holding .coon.<app> and the conflict file (default: working directory)")
	return cmd
}

// runResolve executes one resolve for one app.
func runResolve(cmd *cobra.Command, app, take string, manual bool, dir string) error {
	switch {
	case manual && take != "":
		return failure(errors.New("--manual cannot be combined with --take"))
	case !manual && take == "":
		return failure(errors.New("choose a resolve mode: --take local, --take remote, or --manual"))
	case take != "" && take != "local" && take != "remote":
		return failure(fmt.Errorf("--take must be \"local\" or \"remote\", got %q", take))
	}
	if dir == "" {
		dir = "."
	}

	_, cfg, client, err := envTarget(cmd, dir)
	if err != nil {
		return failure(err)
	}
	if _, err := sync.Resolve(sync.ResolveOptions{
		Ctx:     cmd.Context(),
		Project: cfg,
		App:     app,
		Dir:     dir,
		Take:    take,
		Manual:  manual,
		Client:  client,
		Out:     cmd.OutOrStdout(),
		Err:     cmd.ErrOrStderr(),
	}); err != nil {
		return syncFailure(err)
	}
	return nil
}

// syncFailure maps the sync package's typed errors onto the stable exit codes
// and the "error: <code> <message>" envelope of everything else.
func syncFailure(err error) error {
	var conflict *sync.ConflictError
	if errors.As(err, &conflict) {
		return WithExitCode(ExitConflict, err)
	}
	var forbidden *sync.ForbiddenError
	if errors.As(err, &forbidden) {
		return WithExitCode(ExitForbidden, err)
	}
	return sessionFailure(err)
}
