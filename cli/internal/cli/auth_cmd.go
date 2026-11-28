package cli

import (
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"github.com/coon/cli/internal/api"
	"github.com/coon/cli/internal/config"
	"github.com/coon/cli/internal/oauth"
	"github.com/coon/cli/internal/project"
)

// openBrowserFunc launches the system browser. It is a package variable so
// command tests can drive the loopback listener instead of opening anything.
var openBrowserFunc = oauth.OpenBrowser

// resolveServer applies the spec-locked resolution order from
// plans/08-cli-config.md: --server flag, then the nearest .coon's server, then
// the registry default, then a single-server registry. A .coon that exists but
// does not parse is an error, not a reason to fall back to another server:
// silently talking to a different server is worse than failing.
func resolveServer(cmd *cobra.Command) (config.Server, error) {
	registry, err := config.Load()
	if err != nil {
		return config.Server{}, err
	}
	flag, err := cmd.Flags().GetString("server")
	if err != nil {
		return config.Server{}, err
	}

	projectServer := ""
	// An explicit --server wins outright: a broken .coon must not block a
	// command that named its server explicitly.
	if flag == "" {
		root, discoverErr := project.Discover(".")
		switch {
		case discoverErr == nil:
			cfg, loadErr := project.Load(filepath.Join(root, project.FileName))
			if loadErr != nil {
				return config.Server{}, loadErr
			}
			projectServer = cfg.Server
		case !errors.Is(discoverErr, project.ErrNotInProject):
			return config.Server{}, discoverErr
		}
	}

	name, err := config.ResolveServerName(registry, flag, projectServer)
	if err != nil {
		return config.Server{}, err
	}
	srv, ok := config.Find(registry, name)
	if !ok {
		return config.Server{}, &config.ServerNotFoundError{Name: name}
	}
	return srv, nil
}

// newAPIClient builds a client for a server, wiring --verbose to stderr. The
// api package redacts tokens and bodies, so verbose output is safe to print.
func newAPIClient(cmd *cobra.Command, baseURL string) *api.Client {
	client := api.NewClient(baseURL)
	if verbose(cmd) {
		w := cmd.ErrOrStderr()
		client.Logf = func(format string, args ...any) {
			fmt.Fprintf(w, format+"\n", args...)
		}
	}
	return client
}

// loadValidSession returns the stored session, or the spec-locked exit-2 error
// when it is absent or expired. The expiry check is local: no request is made.
func loadValidSession(name string) (*Session, error) {
	sess, err := LoadSession(name)
	if err != nil {
		return nil, err
	}
	if sess == nil || sess.Token == "" {
		return nil, WithExitCode(ExitAuth, errors.New("not logged in — run: coon login"))
	}
	if !sess.Valid(time.Now()) {
		return nil, WithExitCode(ExitAuth, errors.New("session expired — run: coon login"))
	}
	return sess, nil
}

// newLoginCmd builds `coon login`: the browser loopback flow from
// plans/09-cli-auth.md.
func newLoginCmd() *cobra.Command {
	var port int
	cmd := &cobra.Command{
		Use:   "login",
		Short: "Log in to a server with the browser loopback flow",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runLogin(cmd, port)
		},
	}
	cmd.Flags().IntVar(&port, "port", oauth.DefaultPort,
		"loopback port for the OAuth redirect (must match the URI registered with Google)")
	return cmd
}

// runLogin performs one login: fetch config, run the loopback flow, exchange the
// code, store the session.
func runLogin(cmd *cobra.Command, port int) error {
	ctx := cmd.Context()
	srv, err := resolveServer(cmd)
	if err != nil {
		return failure(err)
	}

	// One client for the whole flow: same base URL, same verbose logger.
	client := newAPIClient(cmd, srv.URL)
	cfg, err := client.GetConfig(ctx)
	if err != nil {
		return failure(err)
	}

	// LoopbackLogin generates the state and PKCE verifier, registers them with
	// POST /api/v1/oauth/start, binds the loopback listener and captures the
	// callback — steps 2-6 of plans/09-cli-auth.md live in the oauth package.
	result, err := oauth.LoopbackLogin(oauth.LoginConfig{
		BaseURL:        srv.URL,
		GoogleClientID: cfg.GoogleClientID,
		Port:           port,
		OpenBrowser:    browserOpener(cmd),
		Logf:           client.Logf,
	})
	if err != nil {
		if errors.Is(err, oauth.ErrStateMismatch) {
			return WithExitCode(ExitFailure, errors.New("state mismatch, abort login"))
		}
		var apiErr *api.Error
		if errors.As(err, &apiErr) {
			return failure(err)
		}
		// Bind failures, timeouts and listener errors are all "cannot complete
		// the login right now" — exit 5.
		return WithExitCode(ExitNetwork, err)
	}

	login, err := client.OAuthCallback(ctx, result.Code, result.Verifier, result.State)
	if err != nil {
		return loginCallbackFailure(err)
	}

	sess := &Session{Token: login.Token, ExpiresAt: login.ExpiresAt, User: login.User}
	if err := SaveSession(srv.Name, sess); err != nil {
		return failure(err)
	}
	fmt.Fprintf(cmd.OutOrStdout(), "logged in as %s (%s)\n", login.User.Email, login.User.Role)
	return nil
}

// browserOpener opens the authorize URL and, when no browser is available,
// prints the URL with a manual instruction and returns nil so the loopback
// listener keeps waiting for a hand-opened URL (plans/09-cli-auth.md step 5).
func browserOpener(cmd *cobra.Command) func(string) error {
	return func(authURL string) error {
		if err := openBrowserFunc(authURL); err != nil {
			fmt.Fprintf(cmd.OutOrStdout(),
				"could not open a browser: %v\nopen it manually, then continue in the browser:\n%s\n",
				err, authURL)
			return nil
		}
		return nil
	}
}

// loginCallbackFailure maps a failed token exchange. The two slot errors are
// exit 3 with their recovery hint; everything else (OAUTH_FAILED, rate limit,
// network, 5xx) means the login could not complete — exit 5, per
// plans/09-cli-auth.md step 7.
func loginCallbackFailure(err error) error {
	var apiErr *api.Error
	if errors.As(err, &apiErr) {
		switch apiErr.Code {
		case "SLOT_NOT_FOUND":
			// The Google email is known to the server, not to this CLI, so the
			// message names the account instead of echoing an address.
			return WithExitCode(ExitForbidden,
				errors.New("no slot for this google account on this server — ask the admin to add one"))
		case "SUB_MISMATCH":
			return WithExitCode(ExitForbidden,
				errors.New("account mismatch — ask the admin to reset your slot"))
		}
	}
	return WithExitCode(ExitNetwork, err)
}

// newLogoutCmd builds `coon logout`: best-effort server revoke, then always
// delete the local session.
func newLogoutCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "logout",
		Short: "Log out of a server and delete the local session",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			srv, err := resolveServer(cmd)
			if err != nil {
				return failure(err)
			}
			sess, err := LoadSession(srv.Name)
			if err != nil {
				return failure(err)
			}
			if sess != nil && sess.Token != "" {
				client := newAPIClient(cmd, srv.URL)
				client.Token = sess.Token
				// A failed revoke never blocks the local delete (plans/09).
				if logoutErr := client.Logout(cmd.Context()); logoutErr != nil && verbose(cmd) {
					ErrorLine(cmd.ErrOrStderr(), logoutErr)
				}
			}
			if err := DeleteSession(srv.Name); err != nil {
				return failure(err)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "logged out of %s\n", srv.Name)
			return nil
		},
	}
}

// newWhoamiCmd builds `coon whoami`: identity plus access summary.
func newWhoamiCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "whoami",
		Short: "Show the current session's identity and access",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runWhoami(cmd, asJSON)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, jsonFlagUsage)
	return cmd
}

// runWhoami checks the local session first, then asks GET /api/v1/me.
func runWhoami(cmd *cobra.Command, asJSON bool) error {
	srv, err := resolveServer(cmd)
	if err != nil {
		return failure(err)
	}
	sess, err := loadValidSession(srv.Name)
	if err != nil {
		return failure(err)
	}

	client := newAPIClient(cmd, srv.URL)
	client.Token = sess.Token
	me, err := client.Me(cmd.Context())
	if err != nil {
		var unauthorized *api.UnauthorizedError
		if errors.As(err, &unauthorized) {
			return WithExitCode(ExitAuth, errors.New("session expired — run: coon login"))
		}
		return failure(err)
	}

	if asJSON {
		return writeJSON(cmd.OutOrStdout(), me)
	}
	w := cmd.OutOrStdout()
	fmt.Fprintln(w, labelLine("email", me.User.Email))
	fmt.Fprintln(w, labelLine("role", me.User.Role))
	fmt.Fprintln(w, labelLine("scopes", scopesLine(me.User, me.Scopes)))
	return nil
}
