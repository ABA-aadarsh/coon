package api

import (
	"context"
	"net/http"
	"net/url"
)

// The env-access endpoints from plans/05-server-api.md. Ids are always UUIDs
// here: the CLI resolves names to ids through ProjectsList before calling.

// AppRef is one app inside a project summary.
type AppRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// EnvRef is one environment inside a project summary.
type EnvRef struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	FileType string `json:"fileType"`
}

// ProjectSummary is one project with its apps and environments, from
// GET /api/v1/projects.
type ProjectSummary struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Apps         []AppRef `json:"apps"`
	Environments []EnvRef `json:"environments"`
}

// ProjectsListResponse is GET /api/v1/projects.
type ProjectsListResponse struct {
	Projects []ProjectSummary `json:"projects"`
}

// EnvResponse is GET /api/v1/projects/:p/apps/:a/envs/:e.
type EnvResponse struct {
	Revision  int               `json:"revision"`
	Values    map[string]string `json:"values"`
	UpdatedAt int64             `json:"updatedAt"`
}

// EnvWriteInput is the PUT body (ZEnvWrite). ExpectedRevision 0 creates the doc;
// Force skips the revision check.
type EnvWriteInput struct {
	ExpectedRevision int               `json:"expectedRevision"`
	Values           map[string]string `json:"values"`
	Force            bool              `json:"force"`
}

// EnvWriteResponse is the 200 body of a write: the new revision.
type EnvWriteResponse struct {
	Revision int `json:"revision"`
}

// ProjectsList lists the projects the session can touch (admin/owner: all).
func (c *Client) ProjectsList(ctx context.Context) (ProjectsListResponse, error) {
	var out ProjectsListResponse
	if err := c.Do(ctx, http.MethodGet, "/api/v1/projects", nil, &out); err != nil {
		return ProjectsListResponse{}, err
	}
	return out, nil
}

// EnvGet reads one env document.
func (c *Client) EnvGet(ctx context.Context, projectID, appID, environmentID string) (EnvResponse, error) {
	var out EnvResponse
	if err := c.Do(ctx, http.MethodGet, envPath(projectID, appID, environmentID), nil, &out); err != nil {
		return EnvResponse{}, err
	}
	return out, nil
}

// EnvPut writes one env document with CAS. force skips the revision check.
func (c *Client) EnvPut(ctx context.Context, projectID, appID, environmentID string, in EnvWriteInput) (EnvWriteResponse, error) {
	var out EnvWriteResponse
	if err := c.Do(ctx, http.MethodPut, envPath(projectID, appID, environmentID), in, &out); err != nil {
		return EnvWriteResponse{}, err
	}
	return out, nil
}

// envPath builds /api/v1/projects/:p/apps/:a/envs/:e with escaped ids.
func envPath(projectID, appID, environmentID string) string {
	return "/api/v1/projects/" + url.PathEscape(projectID) +
		"/apps/" + url.PathEscape(appID) +
		"/envs/" + url.PathEscape(environmentID)
}
