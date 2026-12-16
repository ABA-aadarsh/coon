package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/coon/cli/internal/api"
	"github.com/coon/cli/internal/project"
)

// Interactive init is only possible when stdin is a terminal; prompts are
// carried by these seams so tests inject a reader and a TTY answer instead of
// needing a real console. The stdlib has no portable isatty call
// (golang.org/x/term is not a dependency), so the char-device bit is the test.
var (
	stdinReader     io.Reader = os.Stdin
	stdinIsTerminal           = func() bool {
		info, err := os.Stdin.Stat()
		return err == nil && info.Mode()&os.ModeCharDevice != 0
	}
)

// newInitCmd builds `coon init`: it writes .coon and, unless --project-id is
// given, creates or adopts the server-side project and its environments.
//
// The online half requires a session. An admin/owner creates a missing project
// and environments; a plain user adopts a project they can already see, so
// nobody has to copy UUIDs around. --project-id keeps init fully offline.
func newInitCmd() *cobra.Command {
	var (
		projectName string
		projectID   string
		envList     string
		defaultEnv  bool
		dir         string
		force       bool
		noGitignore bool
	)

	cmd := &cobra.Command{
		Use:   "init",
		Short: "Create the project on the server (admins) and write .coon",
		Long: "Write a .coon project file in the working directory (or --dir).\n" +
			"Without --project-id, init logs in through the existing session: an\n" +
			"admin/owner creates the project and its environments when missing, a\n" +
			"plain user adopts a project they can already see. --project-id skips\n" +
			"the server entirely.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			srv, err := resolveServer(cmd)
			if err != nil {
				return failure(err)
			}

			var envs []project.Environment
			switch {
			case envList != "":
				envs, err = project.ParseEnvironments(envList)
				if err != nil {
					return failure(err)
				}
			case defaultEnv:
				envs = project.DefaultEnvironments()
			}

			if projectID != "" {
				if err := project.ValidateUUID(projectID); err != nil {
					return failure(fmt.Errorf("--project-id: %w", err))
				}
			}

			// Prompts need a terminal and an unanswered name; every flag
			// combination stays scriptable.
			interactive := !cmd.Flags().Changed("project") && stdinIsTerminal()
			if !interactive && strings.TrimSpace(projectName) == "" {
				return failure(errors.New("project name is required"))
			}

			// A session is only required for online resolution. Resolving it
			// before the prompts means a missing login fails fast, not after
			// the user answered questions.
			var resolve func(name string, envs []project.Environment) (string, error)
			if projectID == "" {
				sess, err := loadValidSession(srv.Name)
				if err != nil {
					return failure(err)
				}
				client := newAPIClient(cmd, srv.URL)
				client.Token = sess.Token
				if _, err := client.GetConfig(cmd.Context()); err != nil {
					return failure(err)
				}
				resolve = func(name string, finalEnvs []project.Environment) (string, error) {
					return ensureProject(cmd.Context(), client, name, finalEnvs, cmd.OutOrStdout())
				}
			}

			res, err := project.Init(project.InitOptions{
				Dir:            dir,
				Server:         srv.Name,
				ProjectName:    projectName,
				ProjectID:      projectID,
				Environments:   envs,
				Interactive:    interactive,
				In:             stdinReader,
				Out:            cmd.OutOrStdout(),
				Force:          force,
				SkipGitignore:  noGitignore,
				ResolveProject: resolve,
			})
			if err != nil {
				return failure(err)
			}
			printInitNextSteps(cmd.OutOrStdout(), res)
			return nil
		},
	}

	flags := cmd.Flags()
	flags.StringVar(&projectName, "project", "", "project name (required; prompted when omitted on a terminal)")
	flags.StringVar(&projectID, "project-id", "", "existing server-side project id (uuid); skips the server")
	flags.StringVar(&envList, "envs", "", `environments as name=fileType pairs, e.g. "dev=.dev.vars,prod=.env"`)
	flags.BoolVar(&defaultEnv, "default-env", false, "use the default dev environment instead of prompting")
	flags.StringVar(&dir, "dir", "", "directory that receives .coon (default: working directory)")
	flags.BoolVar(&force, "force", false, "write .coon even when already inside a project")
	flags.BoolVar(&noGitignore, "no-gitignore", false, "skip .gitignore management")
	return cmd
}

// ensureProject returns the id of the server project named name, creating it
// (and the requested environments) when the caller may. A plain user can only
// adopt a project they already see.
func ensureProject(
	ctx context.Context,
	client *api.Client,
	name string,
	envs []project.Environment,
	out io.Writer,
) (string, error) {
	me, err := client.Me(ctx)
	if err != nil {
		return "", err
	}
	list, err := client.ProjectsList(ctx)
	if err != nil {
		return "", err
	}

	found := findProjectByName(list.Projects, name)
	if found == nil {
		if me.User.Role == "user" {
			return "", fmt.Errorf("NOT_FOUND project %q is not visible to this session — ask an admin to create it, or pass --project-id", name)
		}
		created, createErr := client.AdminProjectCreate(ctx, name)
		if createErr == nil {
			fmt.Fprintf(out, "created project %s (%s)\n", created.Name, created.ID)
			for _, env := range envs {
				if _, err := client.AdminEnvCreate(ctx, created.ID, env.Name, env.FileType); err != nil {
					return "", err
				}
				fmt.Fprintf(out, "created environment %s (%s)\n", env.Name, env.FileType)
			}
			return created.ID, nil
		}
		if !isConflictError(createErr) {
			return "", createErr
		}
		// A concurrent create won the race: adopt the row instead of failing.
		list, err = client.ProjectsList(ctx)
		if err != nil {
			return "", err
		}
		found = findProjectByName(list.Projects, name)
		if found == nil {
			return "", fmt.Errorf("CONFLICT project %q exists but is not visible to this session", name)
		}
	}

	if err := ensureEnvironments(ctx, client, me.User.Role, found.ID, found.Environments, envs, out); err != nil {
		return "", err
	}
	fmt.Fprintf(out, "using project %s (%s)\n", found.Name, found.ID)
	return found.ID, nil
}

// ensureEnvironments verifies the environments declared in .coon exist on the
// server with the same file type, creating the missing ones for an admin/owner.
func ensureEnvironments(
	ctx context.Context,
	client *api.Client,
	role string,
	projectID string,
	serverEnvs []api.EnvRef,
	want []project.Environment,
	out io.Writer,
) error {
	existing := make(map[string]string, len(serverEnvs))
	for _, env := range serverEnvs {
		existing[env.Name] = env.FileType
	}

	for _, env := range want {
		if fileType, ok := existing[env.Name]; ok {
			if fileType != env.FileType {
				return fmt.Errorf("environment %q exists on the server as %q but .coon wants %q",
					env.Name, fileType, env.FileType)
			}
			continue
		}
		if role == "user" {
			return fmt.Errorf("NOT_FOUND environment %q is not on the server — ask an admin to create it", env.Name)
		}
		if _, err := client.AdminEnvCreate(ctx, projectID, env.Name, env.FileType); err != nil {
			return err
		}
		fmt.Fprintf(out, "created environment %s (%s)\n", env.Name, env.FileType)
	}
	return nil
}

// findProjectByName picks the summary whose name matches, if any.
func findProjectByName(projects []api.ProjectSummary, name string) *api.ProjectSummary {
	for i := range projects {
		if projects[i].Name == name {
			return &projects[i]
		}
	}
	return nil
}

// printInitNextSteps tells the user what replaces the old manual id dance.
func printInitNextSteps(w io.Writer, res *project.InitResult) {
	cfg := res.Config
	fmt.Fprintf(w, "initialized %s for project %s (%s)\n", project.FileName, cfg.Project.Name, res.ConfigPath)
	fmt.Fprintln(w, "next steps:")
	fmt.Fprintln(w, "  coon app add <app>               # create (admins) or declare the app, scaffold .coon.<app>")
	fmt.Fprintln(w, "  coon sync                        # generate the env files")
	fmt.Fprintln(w, "  # edit values, then: coon push")
}

// newAppCmd builds `coon app`, the per-app project-file commands.
func newAppCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "app",
		Short: "Manage per-app project files",
	}
	cmd.AddCommand(newAppAddCmd(), newAppInitCmd())
	return cmd
}

// newAppAddCmd builds `coon app add <app>`: create the app on the server when
// the caller may, declare it in .coon, and scaffold .coon.<app> in one step.
func newAppAddCmd() *cobra.Command {
	var (
		id      string
		envName string
		path    string
		skipGit bool
	)
	cmd := &cobra.Command{
		Use:   "add <app>",
		Short: "Create the app on the server and scaffold .coon.<app>",
		Long: "Add an app to the nearest .coon and write its .coon.<app> file.\n" +
			"Without --id the app is looked up on the server by name and created\n" +
			"when the caller is an admin/owner. An existing .coon.<app> is never\n" +
			"overwritten. Re-running is safe.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			if err := project.ValidateAppName(name); err != nil {
				return failure(err)
			}

			var (
				root  string
				cfg   *project.Config
				appID = id
			)
			if appID != "" {
				// Offline: discover + load only.
				discovered, err := project.Discover(".")
				if err != nil {
					return failure(err)
				}
				root = discovered
				cfg, err = project.Load(filepath.Join(root, project.FileName))
				if err != nil {
					return failure(err)
				}
			} else {
				// Online: resolve the project and the app (creating it if allowed).
				discovered, loaded, client, err := envTarget(cmd, ".")
				if err != nil {
					return failure(err)
				}
				root, cfg = discovered, loaded
				appID, err = ensureApp(cmd.Context(), client, cfg.Project.ID, cfg.Project.Name, name, cmd.OutOrStdout())
				if err != nil {
					return failure(err)
				}
			}

			updated, added, err := project.AddApp(filepath.Join(root, project.FileName), project.App{Name: name, ID: appID})
			if err != nil {
				return failure(err)
			}
			if added {
				fmt.Fprintf(cmd.OutOrStdout(), "added app %s (%s) to %s\n", name, appID, project.FileName)
			} else {
				fmt.Fprintf(cmd.OutOrStdout(), "app %s is already declared in %s\n", name, project.FileName)
			}

			appFile := project.AppFileName(name)
			appPath := filepath.Join(dirOrCwd(path), appFile)
			if _, statErr := os.Stat(appPath); statErr == nil {
				fmt.Fprintf(cmd.OutOrStdout(), "skipped %s (already exists)\n", appFile)
				return nil
			} else if !errors.Is(statErr, fs.ErrNotExist) {
				return failure(statErr)
			}

			res, err := project.AppInit(project.AppInitOptions{
				Project:       updated,
				AppName:       name,
				Env:           envName,
				Dir:           path,
				SkipGitignore: skipGit,
			})
			if err != nil {
				return failure(err)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "initialized %s (%s, %s)\n",
				appFile, res.Config.Environment, res.Config.FileType)
			return nil
		},
	}
	cmd.Flags().StringVar(&id, "id", "", "server-side app id (skips the server lookup)")
	cmd.Flags().StringVar(&envName, "env", "", "environment from .coon (default: the first one)")
	cmd.Flags().StringVar(&path, "path", "", "directory that receives .coon.<app> (default: working directory)")
	cmd.Flags().BoolVar(&skipGit, "no-gitignore", false, "skip .gitignore management")
	return cmd
}

// ensureApp returns the id of the server app named name, creating it when the
// caller is an admin/owner. projectName is only used in error messages.
func ensureApp(
	ctx context.Context,
	client *api.Client,
	projectID string,
	projectName string,
	name string,
	out io.Writer,
) (string, error) {
	me, err := client.Me(ctx)
	if err != nil {
		return "", err
	}
	list, err := client.ProjectsList(ctx)
	if err != nil {
		return "", err
	}

	summary := findProjectByID(list.Projects, projectID)
	if summary == nil {
		return "", fmt.Errorf("NOT_FOUND project %q is not visible to this session", projectName)
	}

	available := make([]string, 0, len(summary.Apps))
	for _, app := range summary.Apps {
		available = append(available, app.Name)
		if app.Name == name {
			return app.ID, nil
		}
	}

	if me.User.Role == "user" {
		return "", fmt.Errorf("NOT_FOUND app %q not found in project %s%s",
			name, summary.Name, availableHint(available))
	}

	created, createErr := client.AdminAppCreate(ctx, summary.ID, name)
	if createErr == nil {
		fmt.Fprintf(out, "created app %s (%s)\n", created.Name, created.ID)
		return created.ID, nil
	}
	if !isConflictError(createErr) {
		return "", createErr
	}
	// A concurrent create won the race: adopt the existing row.
	list, err = client.ProjectsList(ctx)
	if err != nil {
		return "", err
	}
	summary = findProjectByID(list.Projects, projectID)
	if summary != nil {
		for _, app := range summary.Apps {
			if app.Name == name {
				return app.ID, nil
			}
		}
	}
	return "", fmt.Errorf("CONFLICT app %q exists in project %s but is not visible to this session", name, projectName)
}

// findProjectByID picks the summary whose id matches, if any.
func findProjectByID(projects []api.ProjectSummary, projectID string) *api.ProjectSummary {
	for i := range projects {
		if projects[i].ID == projectID {
			return &projects[i]
		}
	}
	return nil
}

// availableHint renders the server's app names for a NOT_FOUND message.
func availableHint(names []string) string {
	if len(names) == 0 {
		return " (the project has no apps yet — ask an admin to create one)"
	}
	return fmt.Sprintf(" (available: %s)", strings.Join(names, ", "))
}

// isConflictError reports the server's 409 CONFLICT envelope.
func isConflictError(err error) bool {
	var apiErr *api.Error
	return errors.As(err, &apiErr) && apiErr.Code == "CONFLICT"
}

// dirOrCwd returns dir, or the working directory when it is empty.
func dirOrCwd(dir string) string {
	if dir == "" {
		return "."
	}
	return dir
}

// newAppInitCmd builds `coon app init <app>`: one .coon.<app> per directory.
func newAppInitCmd() *cobra.Command {
	var (
		envName     string
		fileType    string
		path        string
		noGitignore bool
	)

	cmd := &cobra.Command{
		Use:   "init <app>",
		Short: "Create a .coon.<app> file for an app declared in .coon",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := project.Discover(".")
			if err != nil {
				return failure(err)
			}
			cfg, err := project.Load(filepath.Join(root, project.FileName))
			if err != nil {
				return failure(err)
			}
			res, err := project.AppInit(project.AppInitOptions{
				Project:       cfg,
				AppName:       args[0],
				Env:           envName,
				FileType:      fileType,
				Dir:           path,
				SkipGitignore: noGitignore,
			})
			if err != nil {
				return failure(err)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "initialized .coon.%s (%s, %s)\n",
				res.Config.App.Name, res.Config.Environment, res.Config.FileType)
			return nil
		},
	}

	flags := cmd.Flags()
	flags.StringVar(&envName, "env", "", "environment from .coon (default: the first one)")
	flags.StringVar(&fileType, "file-type", "", `must match the environment's fileType (.env or .dev.vars)`)
	flags.StringVar(&path, "path", "", "directory that receives .coon.<app> (default: working directory)")
	flags.BoolVar(&noGitignore, "no-gitignore", false, "skip .gitignore management")
	return cmd
}
