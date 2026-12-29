package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/coon/cli/internal/api"
	"github.com/coon/cli/internal/project"
)

// adminAPI bundles what every admin subcommand needs: the resolved server, an
// authenticated client and the command's output streams.
type adminAPI struct {
	cmd    *cobra.Command
	client *api.Client
}

// newAdminAPI resolves the server and requires a valid local session, so the
// admin commands fail with exit 2 before any request when nobody is logged in
// (plans/09-cli-auth.md).
func newAdminAPI(cmd *cobra.Command) (*adminAPI, error) {
	srv, err := resolveServer(cmd)
	if err != nil {
		return nil, err
	}
	sess, err := loadValidSession(srv.Name)
	if err != nil {
		return nil, err
	}
	client := newAPIClient(cmd, srv.URL)
	client.Token = sess.Token
	return &adminAPI{cmd: cmd, client: client}, nil
}

func (a *adminAPI) out() io.Writer { return a.cmd.OutOrStdout() }

func (a *adminAPI) ctx() context.Context { return a.cmd.Context() }

// resolveUser turns an email, a GitHub login or a user id into a slot row. The
// list call is the only lookup the API offers, so names are resolved
// client-side.
func (a *adminAPI) resolveUser(arg string) (api.Slot, error) {
	slots, err := a.client.AdminSlotsList(a.ctx())
	if err != nil {
		return api.Slot{}, err
	}
	byID := project.ValidateUUID(arg) == nil
	for _, slot := range slots.Slots {
		if byID && slot.ID == arg {
			return slot, nil
		}
		if !byID && (strings.EqualFold(slot.Email, arg) || strings.EqualFold(slot.GitHubLogin, arg)) {
			return slot, nil
		}
	}
	return api.Slot{}, fmt.Errorf("NOT_FOUND no user %q; run `coon admin slot list`", arg)
}

// resolveProject turns a project name or id into a project row.
func (a *adminAPI) resolveProject(arg string) (api.Project, error) {
	projects, err := a.client.AdminProjectsList(a.ctx())
	if err != nil {
		return api.Project{}, err
	}
	byID := project.ValidateUUID(arg) == nil
	for _, p := range projects.Projects {
		if (byID && p.ID == arg) || (!byID && p.Name == arg) {
			return p, nil
		}
	}
	return api.Project{}, fmt.Errorf("NOT_FOUND no project %q; run `coon admin project list`", arg)
}

// projectDetail loads a project with its apps and environments, which name
// resolution for app/env/scope commands needs (GET /api/v1/projects).
func (a *adminAPI) projectDetail(projectID string) (api.ProjectSummary, error) {
	list, err := a.client.ProjectsList(a.ctx())
	if err != nil {
		return api.ProjectSummary{}, err
	}
	for _, p := range list.Projects {
		if p.ID == projectID {
			return p, nil
		}
	}
	return api.ProjectSummary{}, fmt.Errorf("NOT_FOUND project %s is not visible to this session", projectID)
}

// findApp matches an app by name or id inside a project summary.
func findApp(p api.ProjectSummary, arg string) (api.AppRef, bool) {
	byID := project.ValidateUUID(arg) == nil
	for _, app := range p.Apps {
		if (byID && app.ID == arg) || (!byID && app.Name == arg) {
			return app, true
		}
	}
	return api.AppRef{}, false
}

// findEnv matches an environment by name or id inside a project summary.
func findEnv(p api.ProjectSummary, arg string) (api.EnvRef, bool) {
	byID := project.ValidateUUID(arg) == nil
	for _, env := range p.Environments {
		if (byID && env.ID == arg) || (!byID && env.Name == arg) {
			return env, true
		}
	}
	return api.EnvRef{}, false
}

// newAdminCmd builds the `coon admin` tree from plans/07-cli-overview.md. Every
// command is non-interactive and every list command takes --json.
func newAdminCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "admin",
		Short: "Administer slots, admins, projects, apps, environments, scopes and audit",
	}
	cmd.AddCommand(
		newAdminSlotCmd(),
		newAdminAdminsCmd(),
		newAdminProjectCmd(),
		newAdminAppCmd(),
		newAdminEnvCmd(),
		newAdminScopeCmd(),
		newAdminAuditCmd(),
		newAdminChatCmd(),
	)
	return cmd
}

// --- slots ---

func newAdminSlotCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "slot",
		Short: "Manage user slots",
	}
	cmd.AddCommand(
		newAdminSlotAddCmd(),
		newAdminSlotListCmd(),
		newAdminSlotRemoveCmd(),
		newAdminSlotResetCmd(),
	)
	return cmd
}

func newAdminSlotAddCmd() *cobra.Command {
	var name string
	cmd := &cobra.Command{
		Use:   "add <email|github-login>",
		Short: "Create a slot for an email or a GitHub username",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := newAdminAPI(cmd)
			if err != nil {
				return failure(err)
			}
			slot, err := a.client.AdminSlotCreate(a.ctx(), args[0], name)
			if err != nil {
				return failure(err)
			}
			identity := slot.Display()
			if identity == "" {
				identity = args[0]
			}
			fmt.Fprintf(a.out(), "created slot %s\n", identity)
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "display name for the slot")
	return cmd
}

func newAdminSlotListCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List slots and their claimed status",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			a, err := newAdminAPI(cmd)
			if err != nil {
				return failure(err)
			}
			slots, err := a.client.AdminSlotsList(a.ctx())
			if err != nil {
				return failure(err)
			}
			if asJSON {
				return writeJSON(a.out(), slots)
			}
			rows := [][]string{{"user", "claimed", "role", "created"}}
			for _, slot := range slots.Slots {
				claimed := "no"
				if slot.Claimed {
					claimed = "yes"
				}
				rows = append(rows, []string{slot.Display(), claimed, slot.Role, formatDate(slot.CreatedAt)})
			}
			return writeRows(a.out(), rows)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, jsonFlagUsage)
	return cmd
}

func newAdminSlotRemoveCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "remove <email|login|id>",
		Short: "Delete a slot with its sessions and scopes",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := newAdminAPI(cmd)
			if err != nil {
				return failure(err)
			}
			user, err := a.resolveUser(args[0])
			if err != nil {
				return failure(err)
			}
			if err := a.client.AdminSlotDelete(a.ctx(), user.ID); err != nil {
				return failure(err)
			}
			fmt.Fprintf(a.out(), "deleted slot %s\n", user.Display())
			return nil
		},
	}
}

func newAdminSlotResetCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "reset <email|login|id>",
		Short: "Unbind the GitHub account from a slot so the next login rebinds it",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := newAdminAPI(cmd)
			if err != nil {
				return failure(err)
			}
			user, err := a.resolveUser(args[0])
			if err != nil {
				return failure(err)
			}
			if err := a.client.AdminSlotReset(a.ctx(), user.ID); err != nil {
				return failure(err)
			}
			fmt.Fprintf(a.out(), "reset slot %s\n", user.Display())
			return nil
		},
	}
}

// --- admins ---

func newAdminAdminsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "admins",
		Short: "Manage admins (owner only)",
	}
	cmd.AddCommand(
		newAdminAdminsListCmd(),
		newAdminAdminsAddCmd(),
		newAdminAdminsRemoveCmd(),
	)
	return cmd
}

func newAdminAdminsListCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List the owner and admins",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			a, err := newAdminAPI(cmd)
			if err != nil {
				return failure(err)
			}
			admins, err := a.client.AdminAdminsList(a.ctx())
			if err != nil {
				return failure(err)
			}
			if asJSON {
				return writeJSON(a.out(), admins)
			}
			rows := [][]string{{"user", "role"}}
			for _, admin := range admins.Admins {
				rows = append(rows, []string{admin.Display(), admin.Role})
			}
			return writeRows(a.out(), rows)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, jsonFlagUsage)
	return cmd
}

func newAdminAdminsAddCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "add <email|id>",
		Short: "Promote a claimed user to admin",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := newAdminAPI(cmd)
			if err != nil {
				return failure(err)
			}
			user, err := a.resolveUser(args[0])
			if err != nil {
				return failure(err)
			}
			if err := a.client.AdminAdminCreate(a.ctx(), user.ID); err != nil {
				return failure(err)
			}
			fmt.Fprintf(a.out(), "promoted %s to admin\n", user.Display())
			return nil
		},
	}
}

func newAdminAdminsRemoveCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "remove <email|id>",
		Short: "Demote an admin back to user",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := newAdminAPI(cmd)
			if err != nil {
				return failure(err)
			}
			user, err := a.resolveUser(args[0])
			if err != nil {
				return failure(err)
			}
			if err := a.client.AdminAdminRemove(a.ctx(), user.ID); err != nil {
				return failure(err)
			}
			fmt.Fprintf(a.out(), "demoted %s to user\n", user.Display())
			return nil
		},
	}
}

// --- projects ---

func newAdminProjectCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "project",
		Short: "Manage projects",
	}
	cmd.AddCommand(
		newAdminProjectCreateCmd(),
		newAdminProjectListCmd(),
		newAdminProjectDeleteCmd(),
	)
	return cmd
}

func newAdminProjectCreateCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "create <name>",
		Short: "Register a project on the server",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := newAdminAPI(cmd)
			if err != nil {
				return failure(err)
			}
			created, err := a.client.AdminProjectCreate(a.ctx(), args[0])
			if err != nil {
				return failure(err)
			}
			fmt.Fprintf(a.out(), "created project %s (%s)\n", created.Name, created.ID)
			return nil
		},
	}
}

func newAdminProjectListCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List projects",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			a, err := newAdminAPI(cmd)
			if err != nil {
				return failure(err)
			}
			projects, err := a.client.AdminProjectsList(a.ctx())
			if err != nil {
				return failure(err)
			}
			if asJSON {
				return writeJSON(a.out(), projects)
			}
			rows := [][]string{{"name", "id"}}
			for _, p := range projects.Projects {
				rows = append(rows, []string{p.Name, p.ID})
			}
			return writeRows(a.out(), rows)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, jsonFlagUsage)
	return cmd
}

func newAdminProjectDeleteCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "delete <name|id>",
		Short: "Delete a project and everything it owns",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := newAdminAPI(cmd)
			if err != nil {
				return failure(err)
			}
			p, err := a.resolveProject(args[0])
			if err != nil {
				return failure(err)
			}
			if err := a.client.AdminProjectDelete(a.ctx(), p.ID); err != nil {
				return failure(err)
			}
			fmt.Fprintf(a.out(), "deleted project %s\n", p.Name)
			return nil
		},
	}
}

// --- apps ---

func newAdminAppCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "app",
		Short: "Manage apps",
	}
	cmd.AddCommand(newAdminAppCreateCmd(), newAdminAppDeleteCmd())
	return cmd
}

func newAdminAppCreateCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "create <project> <name>",
		Short: "Add an app to a project",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := newAdminAPI(cmd)
			if err != nil {
				return failure(err)
			}
			p, err := a.resolveProject(args[0])
			if err != nil {
				return failure(err)
			}
			created, err := a.client.AdminAppCreate(a.ctx(), p.ID, args[1])
			if err != nil {
				return failure(err)
			}
			name := created.Name
			if name == "" {
				name = args[1]
			}
			fmt.Fprintf(a.out(), "created app %s/%s (%s)\n", p.Name, name, created.ID)
			return nil
		},
	}
}

func newAdminAppDeleteCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "delete <project> <app>",
		Short: "Delete an app and its env docs",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := newAdminAPI(cmd)
			if err != nil {
				return failure(err)
			}
			p, err := a.resolveProject(args[0])
			if err != nil {
				return failure(err)
			}
			detail, err := a.projectDetail(p.ID)
			if err != nil {
				return failure(err)
			}
			app, ok := findApp(detail, args[1])
			if !ok {
				return failure(fmt.Errorf("NOT_FOUND app %q not found in project %s", args[1], p.Name))
			}
			if err := a.client.AdminAppDelete(a.ctx(), p.ID, app.ID); err != nil {
				return failure(err)
			}
			fmt.Fprintf(a.out(), "deleted app %s/%s\n", p.Name, app.Name)
			return nil
		},
	}
}

// --- environments ---

func newAdminEnvCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "env",
		Short: "Manage environments",
	}
	cmd.AddCommand(newAdminEnvCreateCmd(), newAdminEnvDeleteCmd())
	return cmd
}

func newAdminEnvCreateCmd() *cobra.Command {
	var fileType string
	cmd := &cobra.Command{
		Use:   "create <project> <name>",
		Short: "Add an environment to a project",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if fileType != project.FileTypeEnv && fileType != project.FileTypeDevVars {
				return failure(fmt.Errorf("--file-type must be %q or %q", project.FileTypeEnv, project.FileTypeDevVars))
			}
			a, err := newAdminAPI(cmd)
			if err != nil {
				return failure(err)
			}
			p, err := a.resolveProject(args[0])
			if err != nil {
				return failure(err)
			}
			created, err := a.client.AdminEnvCreate(a.ctx(), p.ID, args[1], fileType)
			if err != nil {
				return failure(err)
			}
			name := created.Name
			if name == "" {
				name = args[1]
			}
			fmt.Fprintf(a.out(), "created environment %s/%s (%s)\n", p.Name, name, fileType)
			return nil
		},
	}
	cmd.Flags().StringVar(&fileType, "file-type", "", `environment file type (.env or .dev.vars)`)
	return cmd
}

func newAdminEnvDeleteCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "delete <project> <name>",
		Short: "Delete an environment and its env docs",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := newAdminAPI(cmd)
			if err != nil {
				return failure(err)
			}
			p, err := a.resolveProject(args[0])
			if err != nil {
				return failure(err)
			}
			detail, err := a.projectDetail(p.ID)
			if err != nil {
				return failure(err)
			}
			env, ok := findEnv(detail, args[1])
			if !ok {
				return failure(fmt.Errorf("NOT_FOUND environment %q not found in project %s", args[1], p.Name))
			}
			if err := a.client.AdminEnvDelete(a.ctx(), p.ID, env.ID); err != nil {
				return failure(err)
			}
			fmt.Fprintf(a.out(), "deleted environment %s/%s\n", p.Name, env.Name)
			return nil
		},
	}
}

// --- scopes ---

func newAdminScopeCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "scope",
		Short: "Manage per-project scopes",
	}
	cmd.AddCommand(newAdminScopeSetCmd(), newAdminScopeListCmd(), newAdminScopeRemoveCmd())
	return cmd
}

func newAdminScopeSetCmd() *cobra.Command {
	var (
		canRead  bool
		canWrite bool
		apps     string
	)
	cmd := &cobra.Command{
		Use:   "set <user-email|login|id> <project>",
		Short: "Set a user's read/write scope on a project",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !canRead && !canWrite {
				return failure(errors.New("at least one of --read or --write is required"))
			}
			a, err := newAdminAPI(cmd)
			if err != nil {
				return failure(err)
			}
			user, err := a.resolveUser(args[0])
			if err != nil {
				return failure(err)
			}
			p, err := a.resolveProject(args[1])
			if err != nil {
				return failure(err)
			}

			appIDs := []string{}
			appNames := []string{}
			names := splitList(apps)
			if len(names) > 0 {
				detail, err := a.projectDetail(p.ID)
				if err != nil {
					return failure(err)
				}
				for _, name := range names {
					app, ok := findApp(detail, name)
					if !ok {
						return failure(fmt.Errorf("NOT_FOUND app %q not found in project %s", name, p.Name))
					}
					appIDs = append(appIDs, app.ID)
					appNames = append(appNames, app.Name)
				}
			}

			if _, err := a.client.AdminScopeSet(a.ctx(), api.ScopeSetInput{
				UserID:    user.ID,
				ProjectID: p.ID,
				CanRead:   canRead,
				CanWrite:  canWrite,
				AppIDs:    appIDs,
			}); err != nil {
				return failure(err)
			}
			// Print what was sent: an upsert response may omit the row.
			fmt.Fprintf(a.out(), "set scope %s on %s (%s: %s)\n",
				user.Display(), p.Name, accessFlags(canRead, canWrite), appList(appNames))
			return nil
		},
	}
	cmd.Flags().BoolVar(&canRead, "read", false, "grant read access")
	cmd.Flags().BoolVar(&canWrite, "write", false, "grant write access")
	cmd.Flags().StringVar(&apps, "apps", "", "comma-separated app names (default: whole project)")
	return cmd
}

func newAdminScopeListCmd() *cobra.Command {
	var (
		projectArg string
		asJSON     bool
	)
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List scopes",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			a, err := newAdminAPI(cmd)
			if err != nil {
				return failure(err)
			}
			filter := api.ScopeFilter{}
			if projectArg != "" {
				p, err := a.resolveProject(projectArg)
				if err != nil {
					return failure(err)
				}
				filter.ProjectID = p.ID
			}
			scopes, err := a.client.AdminScopesList(a.ctx(), filter)
			if err != nil {
				return failure(err)
			}
			if asJSON {
				return writeJSON(a.out(), scopes)
			}
			rows := [][]string{{"user", "project", "access", "apps"}}
			for _, s := range scopes.Scopes {
				rows = append(rows, []string{
					s.UserDisplay(), s.ProjectName, accessFlags(s.CanRead, s.CanWrite), appList(s.AppIDs),
				})
			}
			return writeRows(a.out(), rows)
		},
	}
	cmd.Flags().StringVar(&projectArg, "project", "", "only scopes on this project (name or id)")
	cmd.Flags().BoolVar(&asJSON, "json", false, jsonFlagUsage)
	return cmd
}

func newAdminScopeRemoveCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "remove <user> <project>",
		Short: "Remove a user's scope on a project",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := newAdminAPI(cmd)
			if err != nil {
				return failure(err)
			}
			user, err := a.resolveUser(args[0])
			if err != nil {
				return failure(err)
			}
			p, err := a.resolveProject(args[1])
			if err != nil {
				return failure(err)
			}
			scopes, err := a.client.AdminScopesList(a.ctx(), api.ScopeFilter{UserID: user.ID, ProjectID: p.ID})
			if err != nil {
				return failure(err)
			}
			if len(scopes.Scopes) == 0 {
				return failure(fmt.Errorf("NOT_FOUND no scope for %s on %s", user.Display(), p.Name))
			}
			if err := a.client.AdminScopeDelete(a.ctx(), scopes.Scopes[0].ID); err != nil {
				return failure(err)
			}
			fmt.Fprintf(a.out(), "removed scope %s on %s\n", user.Display(), p.Name)
			return nil
		},
	}
}

// --- audit ---

func newAdminAuditCmd() *cobra.Command {
	var (
		since      string
		projectArg string
		limit      int
		asJSON     bool
	)
	cmd := &cobra.Command{
		Use:   "audit",
		Short: "Read the audit log (meta only, never env values)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			a, err := newAdminAPI(cmd)
			if err != nil {
				return failure(err)
			}
			filter := api.AuditFilter{Since: since, Limit: limit}
			if projectArg != "" {
				p, err := a.resolveProject(projectArg)
				if err != nil {
					return failure(err)
				}
				filter.ProjectID = p.ID
			}
			events, err := a.client.AdminAudit(a.ctx(), filter)
			if err != nil {
				return failure(err)
			}
			if asJSON {
				return writeJSON(a.out(), events)
			}

			// Resolve project ids to names when the list call works; ids remain
			// readable on their own and the list call is not worth failing for.
			names := map[string]string{}
			if projects, listErr := a.client.AdminProjectsList(a.ctx()); listErr == nil {
				for _, p := range projects.Projects {
					names[p.ID] = p.Name
				}
			}

			rows := [][]string{{"time", "actor", "action", "project", "meta"}}
			for _, event := range events.Events {
				actor := event.ActorEmail
				if actor == "" {
					actor = event.ActorID
				}
				project := names[event.ProjectID]
				if project == "" && event.ProjectID != "" {
					project = event.ProjectID
				}
				rows = append(rows, []string{
					formatTimestamp(event.At), actor, event.Action, project, metaSummary(event.Meta),
				})
			}
			return writeRows(a.out(), rows)
		},
	}
	cmd.Flags().StringVar(&since, "since", "", "only events at or after this ISO 8601 time")
	cmd.Flags().StringVar(&projectArg, "project", "", "only events for this project (name or id)")
	cmd.Flags().IntVar(&limit, "limit", 50, "maximum events to return (server caps at 200)")
	cmd.Flags().BoolVar(&asJSON, "json", false, jsonFlagUsage)
	return cmd
}

// splitList splits a comma-separated flag value, trimming spaces and dropping
// empty entries.
func splitList(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}
