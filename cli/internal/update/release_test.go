package update

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTargetAssetName(t *testing.T) {
	tests := map[string]string{
		"linux/amd64":   "coon-linux-amd64",
		"linux/arm64":   "coon-linux-arm64",
		"darwin/amd64":  "coon-darwin-amd64",
		"darwin/arm64":  "coon-darwin-arm64",
		"windows/amd64": "coon-windows-amd64.exe",
	}
	for platform, want := range tests {
		parts := strings.Split(platform, "/")
		got, err := TargetAssetName(parts[0], parts[1])
		if err != nil || got != want {
			t.Errorf("TargetAssetName(%s) = %q, %v; want %q", platform, got, err, want)
		}
	}
	if _, err := TargetAssetName("windows", "arm64"); err == nil {
		t.Error("TargetAssetName(windows/arm64) unexpectedly supported")
	}
}

func TestFetchLatestRelease(t *testing.T) {
	var gotPath, gotUA string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotUA = r.Header.Get("User-Agent")
		_ = json.NewEncoder(w).Encode(Release{
			TagName: "v1.2.3",
			Body:    "notes",
			Assets:  []Asset{{Name: "coon-linux-amd64", BrowserDownloadURL: "http://example.test/bin"}},
		})
	}))
	defer srv.Close()

	rel, err := FetchLatestRelease(context.Background(), srv.Client(), srv.URL, "owner/repo", "coon/test")
	if err != nil {
		t.Fatalf("FetchLatestRelease: %v", err)
	}
	if gotPath != "/repos/owner/repo/releases/latest" {
		t.Errorf("path = %q", gotPath)
	}
	if gotUA != "coon/test" {
		t.Errorf("User-Agent = %q", gotUA)
	}
	if rel.TagName != "v1.2.3" {
		t.Errorf("TagName = %q", rel.TagName)
	}
	if _, ok := rel.AssetByName("coon-linux-amd64"); !ok {
		t.Error("AssetByName did not find asset")
	}
	if _, ok := rel.AssetByName("missing"); ok {
		t.Error("AssetByName found missing asset")
	}
}

func TestFetchLatestReleaseErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/r/releases/latest":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte("rate limited"))
		}
	}))
	defer srv.Close()
	if _, err := FetchLatestRelease(context.Background(), srv.Client(), srv.URL, "o/r", ""); err == nil {
		t.Error("expected error on non-200")
	}

	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"tag_name":"v1.0.0","prerelease":true}`))
	}))
	defer srv2.Close()
	if _, err := FetchLatestRelease(context.Background(), srv2.Client(), srv2.URL, "o/r", ""); err == nil {
		t.Error("expected error on prerelease payload")
	}
}

func TestDownload(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			_, _ = w.Write([]byte("payload"))
		case "/missing":
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()
	got, err := Download(context.Background(), srv.Client(), srv.URL+"/ok", "coon")
	if err != nil || string(got) != "payload" {
		t.Fatalf("Download = %q, %v", got, err)
	}
	if _, err := Download(context.Background(), srv.Client(), srv.URL+"/missing", "coon"); err == nil {
		t.Error("expected error on 404 download")
	}
}
