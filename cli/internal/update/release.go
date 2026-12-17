package update

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

const (
	// DefaultAPIBaseURL is the GitHub REST API root.
	DefaultAPIBaseURL = "https://api.github.com"
	// DefaultRepository is the GitHub repository that publishes coon releases.
	DefaultRepository = "ABA-aadarsh/coon"
	// ChecksumsAsset is the release checksum manifest name.
	ChecksumsAsset = "checksums.txt"

	maxReleaseBody = 4 << 20
	maxDownload    = 64 << 20
)

// Release is the subset of the GitHub release payload the updater needs.
type Release struct {
	TagName    string  `json:"tag_name"`
	Name       string  `json:"name"`
	Body       string  `json:"body"`
	HTMLURL    string  `json:"html_url"`
	Draft      bool    `json:"draft"`
	Prerelease bool    `json:"prerelease"`
	Assets     []Asset `json:"assets"`
}

// Asset is one downloadable release file.
type Asset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
	Size               int64  `json:"size"`
}

// AssetByName finds a release asset by its exact filename.
func (r Release) AssetByName(name string) (Asset, bool) {
	for _, a := range r.Assets {
		if a.Name == name {
			return a, true
		}
	}
	return Asset{}, false
}

// ReleaseURL returns the API URL for the latest stable release. GitHub's
// /releases/latest endpoint excludes drafts and prereleases by design.
func ReleaseURL(apiBaseURL, repository string) string {
	return strings.TrimRight(apiBaseURL, "/") + "/repos/" + repository + "/releases/latest"
}

// FetchLatestRelease fetches the latest published release from GitHub.
func FetchLatestRelease(ctx context.Context, client *http.Client, apiBaseURL, repository, userAgent string) (Release, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ReleaseURL(apiBaseURL, repository), nil)
	if err != nil {
		return Release{}, fmt.Errorf("build release request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if userAgent != "" {
		req.Header.Set("User-Agent", userAgent)
	} else {
		req.Header.Set("User-Agent", "coon")
	}
	resp, err := client.Do(req)
	if err != nil {
		return Release{}, fmt.Errorf("fetch latest release: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return Release{}, fmt.Errorf("fetch latest release: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var rel Release
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxReleaseBody)).Decode(&rel); err != nil {
		return Release{}, fmt.Errorf("decode latest release: %w", err)
	}
	if strings.TrimSpace(rel.TagName) == "" {
		return Release{}, fmt.Errorf("latest release has no tag_name")
	}
	if rel.Draft || rel.Prerelease {
		return Release{}, fmt.Errorf("latest release %s is a draft or prerelease", rel.TagName)
	}
	return rel, nil
}

// Download fetches one release asset into memory, bounded to 64 MiB.
func Download(ctx context.Context, client *http.Client, url, userAgent string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("build download request: %w", err)
	}
	if userAgent != "" {
		req.Header.Set("User-Agent", userAgent)
	} else {
		req.Header.Set("User-Agent", "coon")
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download %s: HTTP %d", url, resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxDownload+1))
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", url, err)
	}
	if len(data) > maxDownload {
		return nil, fmt.Errorf("download %s: asset exceeds %d bytes", url, maxDownload)
	}
	return data, nil
}

// TargetAssetName maps Go's GOOS/GOARCH to the release asset filename.
func TargetAssetName(goos, goarch string) (string, error) {
	switch goos + "/" + goarch {
	case "linux/amd64", "linux/arm64", "darwin/amd64", "darwin/arm64":
		return "coon-" + goos + "-" + goarch, nil
	case "windows/amd64":
		return "coon-windows-amd64.exe", nil
	default:
		return "", fmt.Errorf("unsupported platform %s/%s", goos, goarch)
	}
}
