package api

import (
	"context"
	"net/http"
)

// Config is the server's public configuration, from GET /api/v1/config.
type Config struct {
	// ServerName is the display name of the server.
	ServerName string `json:"serverName"`
	// APIVersion is the server's API version; it must equal APIVersion.
	APIVersion string `json:"apiVersion"`
	// GitHubClientID is the public OAuth client id used to build the login URL.
	GitHubClientID string `json:"githubClientId"`
}

// User is the identity summary the server returns for a session. Email is empty
// for a slot claimed from a GitHub login before GitHub reported an address (the
// server fills it on the first login, so this is only defensive).
type User struct {
	ID          string `json:"id"`
	Email       string `json:"email"`
	GitHubLogin string `json:"githubLogin"`
	Role        string `json:"role"`
}

// Display names the user by email, falling back to the GitHub login.
func (u User) Display() string {
	if u.Email != "" {
		return u.Email
	}
	if u.GitHubLogin != "" {
		return u.GitHubLogin
	}
	return u.ID
}

// ScopeSummary is one project grant in GET /api/v1/me.
type ScopeSummary struct {
	ProjectID   string `json:"projectId"`
	ProjectName string `json:"projectName"`
	CanRead     bool   `json:"canRead"`
	CanWrite    bool   `json:"canWrite"`
	// AppIDs narrows the grant to specific apps; empty means the whole project.
	AppIDs []string `json:"appIds"`
}

// LoginResponse is the session issued by POST /api/v1/oauth/callback.
type LoginResponse struct {
	Token     string `json:"token"`
	ExpiresAt int64  `json:"expiresAt"`
	User      User   `json:"user"`
}

// MeResponse is GET /api/v1/me: identity plus the caller's access summary.
// Admins and the owner get an empty Scopes with their role in User.Role.
type MeResponse struct {
	User   User           `json:"user"`
	Scopes []ScopeSummary `json:"scopes"`
}

// GetConfig fetches GET /api/v1/config and rejects an unexpected apiVersion
// with *VersionMismatchError, so no other call ever runs against a server this
// CLI does not understand.
func (c *Client) GetConfig(ctx context.Context) (Config, error) {
	var cfg Config
	if err := c.Do(ctx, http.MethodGet, "/api/v1/config", nil, &cfg); err != nil {
		return Config{}, err
	}
	if cfg.APIVersion != APIVersion {
		return Config{}, &VersionMismatchError{Found: cfg.APIVersion}
	}
	return cfg, nil
}

// oauthStartRequest is the POST /api/v1/oauth/start body.
type oauthStartRequest struct {
	State         string `json:"state"`
	CodeChallenge string `json:"codeChallenge"`
	RedirectURI   string `json:"redirectUri"`
}

// OAuthStart registers the state, PKCE challenge and loopback redirect with the
// server before the browser is opened.
func (c *Client) OAuthStart(ctx context.Context, state, codeChallenge, redirectURI string) error {
	body := oauthStartRequest{State: state, CodeChallenge: codeChallenge, RedirectURI: redirectURI}
	return c.Do(ctx, http.MethodPost, "/api/v1/oauth/start", body, nil)
}

// oauthCallbackRequest is the POST /api/v1/oauth/callback body.
type oauthCallbackRequest struct {
	Code         string `json:"code"`
	CodeVerifier string `json:"codeVerifier"`
	State        string `json:"state"`
}

// OAuthCallback exchanges the captured authorization code for a session.
// Its POST alone gets OAuthPostTimeout: the server chains two GitHub
// round-trips before answering, so the stock 10s cap is too tight. The bound
// is enforced even when c.HTTP carries a shorter Timeout (http.Client.Timeout
// cuts off below its own value regardless of the context deadline), by
// shallow-copying the client with a raised timeout for this call.
func (c *Client) OAuthCallback(ctx context.Context, code, codeVerifier, state string) (LoginResponse, error) {
	var login LoginResponse
	body := oauthCallbackRequest{Code: code, CodeVerifier: codeVerifier, State: state}

	ctx, cancel := context.WithTimeout(ctx, OAuthPostTimeout)
	defer cancel()
	base := c.httpClient()
	if base.Timeout < OAuthPostTimeout {
		raised := *base
		raised.Timeout = OAuthPostTimeout
		scoped := *c
		scoped.HTTP = &raised
		c = &scoped
	}

	if err := c.Do(ctx, http.MethodPost, "/api/v1/oauth/callback", body, &login); err != nil {
		return LoginResponse{}, err
	}
	return login, nil
}

// Logout revokes the session presented by c.Token.
func (c *Client) Logout(ctx context.Context) error {
	return c.Do(ctx, http.MethodPost, "/api/v1/auth/logout", nil, nil)
}

// Me returns the identity and access summary for the session token.
func (c *Client) Me(ctx context.Context) (MeResponse, error) {
	var me MeResponse
	if err := c.Do(ctx, http.MethodGet, "/api/v1/me", nil, &me); err != nil {
		return MeResponse{}, err
	}
	return me, nil
}
