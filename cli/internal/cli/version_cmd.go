package cli

import (
	"fmt"
	"runtime"

	"github.com/spf13/cobra"

	"github.com/coon/cli/internal/version"
)

// newVersionCmd builds `coon version`. It prints the same version string as
// `coon --version` plus the build metadata injected by scripts/build.sh.
func newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print version and build information",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "coon version %s\n", version.Version)
			fmt.Fprintf(out, "commit: %s\n", orUnknown(version.Commit))
			fmt.Fprintf(out, "built: %s\n", orUnknown(version.BuildDate))
			fmt.Fprintf(out, "go: %s\n", runtime.Version())
			return nil
		},
	}
}

// orUnknown renders empty ldflags metadata without leaving a blank value.
func orUnknown(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}
