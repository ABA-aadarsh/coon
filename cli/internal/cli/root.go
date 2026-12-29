// Package cli wires the cobra command tree for the coon CLI.
package cli

import (
	"github.com/spf13/cobra"

	"github.com/coon/cli/internal/version"
)

// NewRootCmd builds the root command and registers the full v1 command tree
// from plans/07-cli-overview.md.
func NewRootCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "coon",
		Short: "CLI-first environment manager",
		Long: "coon — a CLI-first environment (secrets / env vars) manager for personal\n" +
			"and small-team projects. Env values are pulled from a self-hosted server\n" +
			"you trust.",
		Version:       version.Version,
		SilenceUsage:  true,
		SilenceErrors: true,

		// Runnable so `coon` prints help (with its Usage block) instead of
		// exiting silently; NoArgs keeps `coon <typo>` an error, not a no-op.
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}

	// Prints "coon <semver>" with no extra decoration.
	cmd.SetVersionTemplate("coon {{.Version}}\n")

	cmd.PersistentFlags().String("server", "", "server name from the local registry")
	cmd.PersistentFlags().Bool("verbose", false, "print HTTP request lines to stderr")

	cmd.AddCommand(
		newServerCmd(),
		newLoginCmd(),
		newLogoutCmd(),
		newWhoamiCmd(),
		newInitCmd(),
		newAppCmd(),
		newSyncCmd(),
		newPushCmd(),
		newResolveCmd(),
		newErrorsCmd(),
		newVersionCmd(),
		newUpdateCmd(),
		newAdminCmd(),
		newChatCmd(),
	)

	return cmd
}

// Execute runs the root command with the process arguments. Errors are returned
// unwrapped for main to print once; main maps them via ExitCodeFor. Every
// failure is first recorded in the local error log (best-effort, see
// recordFailure), the single point where all command errors funnel.
func Execute() error {
	cmd := NewRootCmd()
	executed, err := cmd.ExecuteC()
	if err != nil {
		recordFailure(executed, err)
	}
	return err
}
