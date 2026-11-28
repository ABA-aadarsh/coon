package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/coon/cli/internal/config"
)

// `coon server` manages the local registry (plans/08-cli-config.md). Nothing
// here talks to a server; every command reads and rewrites config.json.
func newServerCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "server",
		Short: "Manage the local server registry",
	}
	cmd.AddCommand(
		newServerAddCmd(),
		newServerListCmd(),
		newServerUseCmd(),
		newServerRemoveCmd(),
	)
	return cmd
}

// newServerAddCmd registers a server, validating the name grammar and the
// https-only URL rule.
func newServerAddCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "add <name> <url>",
		Short: "Add a server to the registry",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			name, rawURL := args[0], args[1]
			registry, err := config.Load()
			if err != nil {
				return failure(err)
			}
			if err := config.Add(registry, name, rawURL); err != nil {
				return failure(err)
			}
			if err := config.Save(registry); err != nil {
				return failure(err)
			}
			srv, ok := config.Find(registry, name)
			if !ok {
				return failure(fmt.Errorf("server %q vanished from the registry", name))
			}
			// A name only becomes available again after a removal, so any
			// session file left under it belongs to the old server. Drop it:
			// a fresh registration must never inherit, or send, an old token.
			if err := DeleteSession(name); err != nil {
				return failure(err)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "added server %s (%s)\n", srv.Name, srv.URL)
			return nil
		},
	}
}

// newServerListCmd lists the registry; --json prints config.json's shape.
func newServerListCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List registered servers",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			registry, err := config.Load()
			if err != nil {
				return failure(err)
			}
			if asJSON {
				return writeJSON(cmd.OutOrStdout(), registry)
			}
			if len(registry.Servers) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "no servers registered; run `coon server add <name> <url>`")
				return nil
			}
			rows := [][]string{{"name", "url", "default"}}
			for _, srv := range config.List(registry) {
				mark := ""
				if srv.Name == registry.DefaultServer {
					mark = "*"
				}
				rows = append(rows, []string{srv.Name, srv.URL, mark})
			}
			return writeRows(cmd.OutOrStdout(), rows)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, jsonFlagUsage)
	return cmd
}

// newServerUseCmd selects the default server.
func newServerUseCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "use <name>",
		Short: "Set the default server",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			registry, err := config.Load()
			if err != nil {
				return failure(err)
			}
			if err := config.Use(registry, args[0]); err != nil {
				return failure(err)
			}
			if err := config.Save(registry); err != nil {
				return failure(err)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "default server is now %s\n", args[0])
			return nil
		},
	}
}

// newServerRemoveCmd deletes a server from the registry. The stored session is
// deleted too: the name stays free for reuse, and a stale token must never be
// sent to a server later registered under the same name.
func newServerRemoveCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "remove <name>",
		Short: "Remove a server from the registry",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			registry, err := config.Load()
			if err != nil {
				return failure(err)
			}
			if err := config.Remove(registry, args[0]); err != nil {
				return failure(err)
			}
			if err := config.Save(registry); err != nil {
				return failure(err)
			}
			if err := DeleteSession(args[0]); err != nil {
				return failure(err)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "removed server %s\n", args[0])
			return nil
		},
	}
}
