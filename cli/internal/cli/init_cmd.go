package cli

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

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

// newInitCmd builds `coon init`: offline project scaffolding
// (plans/08-cli-config.md). It never creates server-side resources.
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
		Short: "Create a .coon project file",
		Long: "Scaffold a .coon project file in the working directory (or --dir).\n" +
			"init is offline: it does not create anything on the server, so the\n" +
			"project must be registered by an admin before sync works.",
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

			res, err := project.Init(project.InitOptions{
				Dir:           dir,
				Server:        srv.Name,
				ProjectName:   projectName,
				ProjectID:     projectID,
				Environments:  envs,
				Interactive:   interactive,
				In:            stdinReader,
				Out:           cmd.OutOrStdout(),
				Force:         force,
				SkipGitignore: noGitignore,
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
	flags.StringVar(&projectID, "project-id", "", "server-side project id to reuse (uuid)")
	flags.StringVar(&envList, "envs", "", `environments as name=fileType pairs, e.g. "dev=.dev.vars,prod=.env"`)
	flags.BoolVar(&defaultEnv, "default-env", false, "use the default dev environment instead of prompting")
	flags.StringVar(&dir, "dir", "", "directory that receives .coon (default: working directory)")
	flags.BoolVar(&force, "force", false, "write .coon even when already inside a project")
	flags.BoolVar(&noGitignore, "no-gitignore", false, "skip .gitignore management")
	return cmd
}

// printInitNextSteps prints the guidance from plans/08-cli-config.md: the
// project exists only locally until an admin registers it, and the server-side
// id has to be pasted back into .coon.
func printInitNextSteps(w io.Writer, res *project.InitResult) {
	cfg := res.Config
	fmt.Fprintf(w, "initialized %s for project %s (%s)\n", project.FileName, cfg.Project.Name, res.ConfigPath)
	fmt.Fprintln(w, "init creates nothing on the server. next steps:")
	fmt.Fprintf(w, "  1. ask an admin to register the project:  coon admin project create %s\n", cfg.Project.Name)
	fmt.Fprintf(w, "  2. set project.id in %s to the id the admin gets back\n", res.ConfigPath)
	fmt.Fprintf(w, "     (scripted: coon init --project-id <id> --force, or edit the file)\n")
	if res.ProjectIDGenerated {
		fmt.Fprintln(w, "a local project id was generated for now")
	}
}

// newAppCmd builds `coon app`, the per-app project-file commands.
func newAppCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "app",
		Short: "Manage per-app project files",
	}
	cmd.AddCommand(newAppInitCmd())
	return cmd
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
