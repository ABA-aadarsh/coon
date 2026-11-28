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
	// GoogleClientID is the public OAuth client id used to build the login URL.
	GoogleClientID string `json:"googleClientId"`
}

// User is the identity summary the server returns for a session.
type User struct {
	ID    string `json:"id"`
	Email string `json:"email"`
	Role  string `json:"role"`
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
}

// OAuthStart registers the state and PKCE challenge with the server before the
// browser is opened.
func (c *Client) OAuthStart(ctx context.Context, state, codeChallenge string) error {
	body := oauthStartRequest{State: state, CodeChallenge: codeChallenge}
	return c.Do(ctx, http.MethodPost, "/api/v1/oauth/start", body, nil)
}

// oauthCallbackRequest is the POST /api/v1/oauth/callback body.
type oauthCallbackRequest struct {
	Code         string `json:"code"`
	CodeVerifier string `json:"codeVerifier"`
	State        string `json:"state"`
}

// OAuthCallback exchanges the captured authorization code for a session.
func (c *Client) OAuthCallback(ctx context.Context, code, codeVerifier, state string) (LoginResponse, error) {
	var login LoginResponse
	body := oauthCallbackRequest{Code: code, CodeVerifier: codeVerifier, State: state}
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
