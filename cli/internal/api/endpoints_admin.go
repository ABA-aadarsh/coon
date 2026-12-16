package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// The admin surface from plans/05-server-api.md. Every method is a thin typed
// wrapper over Do: shapes carry the server's exact camelCase JSON, and every
// error keeps the *Error envelope so the command layer can map it.

// AdminUser is one user row as the admin endpoints return it (TUser in
// plans/02-data-model.md). Email is null for a slot created from a login and not
// yet claimed, and Name is null for a slot that never logged in.
type AdminUser struct {
	ID          string  `json:"id"`
	Email       string  `json:"email"`
	GitHubLogin string  `json:"githubLogin"`
	Name        *string `json:"name"`
	Role        string  `json:"role"`
	CreatedAt   int64   `json:"createdAt"`
	UpdatedAt   int64   `json:"updatedAt"`
}

// Display names the user by email, falling back to the GitHub login and then id.
func (u AdminUser) Display() string {
	if u.Email != "" {
		return u.Email
	}
	if u.GitHubLogin != "" {
		return u.GitHubLogin
	}
	return u.ID
}

// Slot is one row of GET /api/v1/admin/slots: a user plus its bound status.
type Slot struct {
	ID          string  `json:"id"`
	Email       string  `json:"email"`
	GitHubLogin string  `json:"githubLogin"`
	Name        *string `json:"name"`
	Role        string  `json:"role"`
	Claimed     bool    `json:"claimed"`
	CreatedAt   int64   `json:"createdAt"`
}

// Display names the slot by email, falling back to the GitHub login and then id.
func (s Slot) Display() string {
	if s.Email != "" {
		return s.Email
	}
	if s.GitHubLogin != "" {
		return s.GitHubLogin
	}
	return s.ID
}

// SlotsResponse is GET /api/v1/admin/slots.
type SlotsResponse struct {
	Slots []Slot `json:"slots"`
}

// AdminsResponse is GET /api/v1/admin/admins.
type AdminsResponse struct {
	Admins []AdminUser `json:"admins"`
}

// Project is one project row (TProject).
type Project struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	CreatedAt int64  `json:"createdAt"`
	UpdatedAt int64  `json:"updatedAt"`
}

// ProjectsResponse is GET /api/v1/admin/projects.
type ProjectsResponse struct {
	Projects []Project `json:"projects"`
}

// App is one app row (TApp).
type App struct {
	ID        string `json:"id"`
	ProjectID string `json:"projectId"`
	Name      string `json:"name"`
	CreatedAt int64  `json:"createdAt"`
	UpdatedAt int64  `json:"updatedAt"`
}

// Environment is one environment row (TEnvironment).
type Environment struct {
	ID        string `json:"id"`
	ProjectID string `json:"projectId"`
	Name      string `json:"name"`
	FileType  string `json:"fileType"`
	CreatedAt int64  `json:"createdAt"`
	UpdatedAt int64  `json:"updatedAt"`
}

// ScopeRow is one scope as GET /api/v1/admin/scopes returns it: the ZScope
// fields plus the joined user identity and project name.
type ScopeRow struct {
	ID          string   `json:"id"`
	UserID      string   `json:"userId"`
	ProjectID   string   `json:"projectId"`
	CanRead     bool     `json:"canRead"`
	CanWrite    bool     `json:"canWrite"`
	AppIDs      []string `json:"appIds"`
	UserEmail   string   `json:"userEmail"`
	UserLogin   string   `json:"userLogin"`
	ProjectName string   `json:"projectName"`
}

// UserDisplay names the scoped user by email, falling back to the login and id.
func (s ScopeRow) UserDisplay() string {
	if s.UserEmail != "" {
		return s.UserEmail
	}
	if s.UserLogin != "" {
		return s.UserLogin
	}
	return s.UserID
}

// ScopesResponse is GET /api/v1/admin/scopes.
type ScopesResponse struct {
	Scopes []ScopeRow `json:"scopes"`
}

// ScopeFilter narrows GET /api/v1/admin/scopes; empty fields are omitted.
type ScopeFilter struct {
	UserID    string
	ProjectID string
}

// ScopeSetInput is the PUT /api/v1/admin/scopes body (ZScopeSet). AppIDs empty
// means the whole project.
type ScopeSetInput struct {
	UserID    string   `json:"userId"`
	ProjectID string   `json:"projectId"`
	CanRead   bool     `json:"canRead"`
	CanWrite  bool     `json:"canWrite"`
	AppIDs    []string `json:"appIds"`
}

// AuditEvent is one row of GET /api/v1/admin/audit (TAuditEvent). The nullable
// columns decode to zero values; Meta is the raw JSON object, never values.
type AuditEvent struct {
	ID            string          `json:"id"`
	At            int64           `json:"at"`
	ActorEmail    string          `json:"actorEmail"`
	ActorID       string          `json:"actorId"`
	Action        string          `json:"action"`
	ProjectID     string          `json:"projectId"`
	AppID         string          `json:"appId"`
	EnvironmentID string          `json:"environmentId"`
	Meta          json.RawMessage `json:"meta"`
	IP            string          `json:"ip"`
}

// AuditResponse is GET /api/v1/admin/audit. NextOffset is null on the last page.
type AuditResponse struct {
	Events     []AuditEvent `json:"events"`
	NextOffset *int         `json:"nextOffset"`
}

// AuditFilter narrows GET /api/v1/admin/audit. Since is passed through verbatim
// (the server owns its timestamp syntax); zero-values are omitted.
type AuditFilter struct {
	Since     string
	ProjectID string
	ActorID   string
	Limit     int
	Offset    int
}

// AdminSlotsList returns every user with its slot status.
func (c *Client) AdminSlotsList(ctx context.Context) (SlotsResponse, error) {
	var out SlotsResponse
	if err := c.Do(ctx, http.MethodGet, "/api/v1/admin/slots", nil, &out); err != nil {
		return SlotsResponse{}, err
	}
	return out, nil
}

// AdminSlotCreate creates an unclaimed slot (role "user") for an email or a
// GitHub login: a value containing "@" is stored as the email, anything else as
// the login.
func (c *Client) AdminSlotCreate(ctx context.Context, identity, name string) (Slot, error) {
	body := struct {
		Email       string `json:"email,omitempty"`
		GitHubLogin string `json:"githubLogin,omitempty"`
		Name        string `json:"name,omitempty"`
	}{Name: name}
	if strings.Contains(identity, "@") {
		body.Email = identity
	} else {
		body.GitHubLogin = identity
	}
	var out Slot
	if err := c.Do(ctx, http.MethodPost, "/api/v1/admin/slots", body, &out); err != nil {
		return Slot{}, err
	}
	return out, nil
}

// AdminSlotDelete deletes a user row with its sessions and scopes.
func (c *Client) AdminSlotDelete(ctx context.Context, userID string) error {
	return c.Do(ctx, http.MethodDelete, "/api/v1/admin/slots/"+url.PathEscape(userID), nil, nil)
}

// AdminSlotReset unbinds the GitHub account from a slot so the next login
// rebinds it.
func (c *Client) AdminSlotReset(ctx context.Context, userID string) error {
	return c.Do(ctx, http.MethodPost, "/api/v1/admin/slots/"+url.PathEscape(userID)+"/reset", nil, nil)
}

// AdminAdminsList returns the owner and every admin.
func (c *Client) AdminAdminsList(ctx context.Context) (AdminsResponse, error) {
	var out AdminsResponse
	if err := c.Do(ctx, http.MethodGet, "/api/v1/admin/admins", nil, &out); err != nil {
		return AdminsResponse{}, err
	}
	return out, nil
}

// AdminAdminCreate promotes a claimed user to admin.
func (c *Client) AdminAdminCreate(ctx context.Context, userID string) error {
	body := struct {
		UserID string `json:"userId"`
	}{UserID: userID}
	return c.Do(ctx, http.MethodPost, "/api/v1/admin/admins", body, nil)
}

// AdminAdminRemove demotes an admin back to user.
func (c *Client) AdminAdminRemove(ctx context.Context, userID string) error {
	return c.Do(ctx, http.MethodDelete, "/api/v1/admin/admins/"+url.PathEscape(userID), nil, nil)
}

// AdminProjectsList returns every project's id and name.
func (c *Client) AdminProjectsList(ctx context.Context) (ProjectsResponse, error) {
	var out ProjectsResponse
	if err := c.Do(ctx, http.MethodGet, "/api/v1/admin/projects", nil, &out); err != nil {
		return ProjectsResponse{}, err
	}
	return out, nil
}

// AdminProjectCreate registers a project on the server.
func (c *Client) AdminProjectCreate(ctx context.Context, name string) (Project, error) {
	body := struct {
		Name string `json:"name"`
	}{Name: name}
	var out Project
	if err := c.Do(ctx, http.MethodPost, "/api/v1/admin/projects", body, &out); err != nil {
		return Project{}, err
	}
	return out, nil
}

// AdminProjectDelete deletes a project and everything it owns.
func (c *Client) AdminProjectDelete(ctx context.Context, projectID string) error {
	return c.Do(ctx, http.MethodDelete, "/api/v1/admin/projects/"+url.PathEscape(projectID), nil, nil)
}

// AdminAppCreate adds an app to a project.
func (c *Client) AdminAppCreate(ctx context.Context, projectID, name string) (App, error) {
	body := struct {
		Name string `json:"name"`
	}{Name: name}
	path := "/api/v1/admin/projects/" + url.PathEscape(projectID) + "/apps"
	var out App
	if err := c.Do(ctx, http.MethodPost, path, body, &out); err != nil {
		return App{}, err
	}
	return out, nil
}

// AdminAppDelete deletes an app and its env docs.
func (c *Client) AdminAppDelete(ctx context.Context, projectID, appID string) error {
	path := "/api/v1/admin/projects/" + url.PathEscape(projectID) + "/apps/" + url.PathEscape(appID)
	return c.Do(ctx, http.MethodDelete, path, nil, nil)
}

// AdminEnvCreate adds an environment to a project.
func (c *Client) AdminEnvCreate(ctx context.Context, projectID, name, fileType string) (Environment, error) {
	body := struct {
		Name     string `json:"name"`
		FileType string `json:"fileType"`
	}{Name: name, FileType: fileType}
	path := "/api/v1/admin/projects/" + url.PathEscape(projectID) + "/environments"
	var out Environment
	if err := c.Do(ctx, http.MethodPost, path, body, &out); err != nil {
		return Environment{}, err
	}
	return out, nil
}

// AdminEnvDelete deletes an environment and its env docs.
func (c *Client) AdminEnvDelete(ctx context.Context, projectID, environmentID string) error {
	path := "/api/v1/admin/projects/" + url.PathEscape(projectID) + "/environments/" + url.PathEscape(environmentID)
	return c.Do(ctx, http.MethodDelete, path, nil, nil)
}

// AdminScopesList lists scope rows, optionally filtered by user and/or project.
func (c *Client) AdminScopesList(ctx context.Context, filter ScopeFilter) (ScopesResponse, error) {
	q := url.Values{}
	if filter.UserID != "" {
		q.Set("userId", filter.UserID)
	}
	if filter.ProjectID != "" {
		q.Set("projectId", filter.ProjectID)
	}
	path := "/api/v1/admin/scopes"
	if encoded := q.Encode(); encoded != "" {
		path += "?" + encoded
	}
	var out ScopesResponse
	if err := c.Do(ctx, http.MethodGet, path, nil, &out); err != nil {
		return ScopesResponse{}, err
	}
	return out, nil
}

// AdminScopeSet upserts one user's scope for one project.
func (c *Client) AdminScopeSet(ctx context.Context, in ScopeSetInput) (ScopeRow, error) {
	if in.AppIDs == nil {
		in.AppIDs = []string{}
	}
	var out ScopeRow
	if err := c.Do(ctx, http.MethodPut, "/api/v1/admin/scopes", in, &out); err != nil {
		return ScopeRow{}, err
	}
	return out, nil
}

// AdminScopeDelete removes a scope row by its id.
func (c *Client) AdminScopeDelete(ctx context.Context, scopeID string) error {
	return c.Do(ctx, http.MethodDelete, "/api/v1/admin/scopes/"+url.PathEscape(scopeID), nil, nil)
}

// AdminAudit lists audit events, newest first.
func (c *Client) AdminAudit(ctx context.Context, filter AuditFilter) (AuditResponse, error) {
	q := url.Values{}
	if filter.Since != "" {
		q.Set("since", filter.Since)
	}
	if filter.ProjectID != "" {
		q.Set("projectId", filter.ProjectID)
	}
	if filter.ActorID != "" {
		q.Set("actorId", filter.ActorID)
	}
	if filter.Limit > 0 {
		q.Set("limit", strconv.Itoa(filter.Limit))
	}
	if filter.Offset > 0 {
		q.Set("offset", strconv.Itoa(filter.Offset))
	}
	path := "/api/v1/admin/audit"
	if encoded := q.Encode(); encoded != "" {
		path += "?" + encoded
	}
	var out AuditResponse
	if err := c.Do(ctx, http.MethodGet, path, nil, &out); err != nil {
		return AuditResponse{}, err
	}
	return out, nil
}
