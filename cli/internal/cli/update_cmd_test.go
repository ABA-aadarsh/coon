package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/coon/cli/internal/update"
	"github.com/coon/cli/internal/version"
)

var updateTestdataDir = func() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "update", "testdata")
}()

func readUpdateFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(updateTestdataDir, name))
	if err != nil {
		t.Fatalf("read update fixture %s: %v", name, err)
	}
	return data
}

// updateServerConfig describes one fake GitHub release server.
type updateServerConfig struct {
	tag            string
	body           string
	binary         []byte
	checksumsText  string // when empty, computed for binary
	signature      []byte
	omitSigAsset   bool
	omitSumsAsset  bool
	binaryFileName string
}

// startUpdateServer serves the release JSON and its assets and points the
// update command's API seam at it.
func startUpdateServer(t *testing.T, cfg updateServerConfig) {
	t.Helper()
	if cfg.binaryFileName == "" {
		name, err := update.TargetAssetName(runtime.GOOS, runtime.GOARCH)
		if err != nil {
			t.Fatalf("target asset: %v", err)
		}
		cfg.binaryFileName = name
	}
	if cfg.checksumsText == "" {
		cfg.checksumsText = update.Checksum(cfg.binary) + "  " + cfg.binaryFileName + "\n"
	}
	var assets []update.Asset
	addAsset := func(name string) {
		assets = append(assets, update.Asset{Name: name})
	}
	addAsset(cfg.binaryFileName)
	if !cfg.omitSumsAsset {
		addAsset(update.ChecksumsAsset)
	}
	if !cfg.omitSigAsset {
		addAsset(cfg.binaryFileName + ".asc")
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/test/repo/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		base := "http://" + r.Host + "/assets/"
		for i := range assets {
			assets[i].BrowserDownloadURL = base + assets[i].Name
		}
		rel := update.Release{
			TagName: cfg.tag,
			Name:    cfg.tag,
			Body:    cfg.body,
			HTMLURL: "https://example.test/ABA-aadarsh/coon/releases/" + cfg.tag,
			Assets:  assets,
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(rel)
	})
	mux.HandleFunc("GET /assets/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/assets/")
		switch name {
		case cfg.binaryFileName:
			_, _ = w.Write(cfg.binary)
		case update.ChecksumsAsset:
			_, _ = io.WriteString(w, cfg.checksumsText)
		case cfg.binaryFileName + ".asc":
			_, _ = w.Write(cfg.signature)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	prevBase, prevRepo, prevClient := updateAPIBaseURL, updateRepository, updateHTTPClient
	updateAPIBaseURL, updateRepository = srv.URL, "test/repo"
	updateHTTPClient = srv.Client()
	t.Cleanup(func() {
		updateAPIBaseURL, updateRepository, updateHTTPClient = prevBase, prevRepo, prevClient
	})
}

// prepareUpdateTest points version metadata, the pinned key and the executable
// path at the given test values and restores them on cleanup.
func prepareUpdateTest(t *testing.T, currentVersion, key, target string) {
	t.Helper()
	prevVersion := version.Version
	version.Version = currentVersion
	prevKey, prevExe := updatePublicKey, updateExecutablePath
	updatePublicKey = func() string { return key }
	updateExecutablePath = func() (string, error) { return target, nil }
	t.Cleanup(func() {
		version.Version = prevVersion
		updatePublicKey, updateExecutablePath = prevKey, prevExe
	})
}

func makeUpdateTarget(t *testing.T) string {
	t.Helper()
	target := filepath.Join(t.TempDir(), "coon")
	if err := os.WriteFile(target, []byte("old binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	return target
}

func TestUpdateCheckOnly(t *testing.T) {
	isolateConfig(t)
	noProject(t)
	noTerminal(t)

	artifact := readUpdateFixture(t, "artifact.txt")
	startUpdateServer(t, updateServerConfig{
		tag:       "v1.1.0",
		body:      "## Changes\n- new thing",
		binary:    artifact,
		signature: readUpdateFixture(t, "sig_rsa.asc"),
	})
	target := makeUpdateTarget(t)
	prepareUpdateTest(t, "1.0.0", string(readUpdateFixture(t, "key_rsa.asc")), target)

	stdout, stderr, code := run(t, "update", "--check")
	if code != ExitOK {
		t.Fatalf("update --check exit = %d (stderr: %s)", code, stderr)
	}
	for _, want := range []string{"current: 1.0.0", "latest: v1.1.0", "update available: 1.0.0 -> v1.1.0"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout %q missing %q", stdout, want)
		}
	}
	got, _ := os.ReadFile(target)
	if string(got) != "old binary" {
		t.Errorf("--check modified the binary: %q", got)
	}
}

func TestUpdateUpToDate(t *testing.T) {
	isolateConfig(t)
	noProject(t)
	noTerminal(t)

	artifact := readUpdateFixture(t, "artifact.txt")
	startUpdateServer(t, updateServerConfig{
		tag:       "v1.1.0",
		binary:    artifact,
		signature: readUpdateFixture(t, "sig_rsa.asc"),
	})
	target := makeUpdateTarget(t)
	prepareUpdateTest(t, "1.1.0", string(readUpdateFixture(t, "key_rsa.asc")), target)

	stdout, stderr, code := run(t, "update")
	if code != ExitOK {
		t.Fatalf("update exit = %d (stderr: %s)", code, stderr)
	}
	if !strings.Contains(stdout, "up to date") {
		t.Errorf("stdout = %q, want up-to-date message", stdout)
	}
	got, _ := os.ReadFile(target)
	if string(got) != "old binary" {
		t.Errorf("up-to-date update modified the binary: %q", got)
	}
}

func TestUpdateDeclinedPromptLeavesBinary(t *testing.T) {
	isolateConfig(t)
	noProject(t)
	fakeTerminal(t, "n\n")

	artifact := readUpdateFixture(t, "artifact.txt")
	startUpdateServer(t, updateServerConfig{
		tag:       "v1.1.0",
		body:      "release notes here",
		binary:    artifact,
		signature: readUpdateFixture(t, "sig_rsa.asc"),
	})
	target := makeUpdateTarget(t)
	prepareUpdateTest(t, "1.0.0", string(readUpdateFixture(t, "key_rsa.asc")), target)

	stdout, stderr, code := run(t, "update")
	if code != ExitOK {
		t.Fatalf("update exit = %d (stderr: %s)", code, stderr)
	}
	if !strings.Contains(stdout, "release notes here") {
		t.Errorf("stdout %q did not show release notes before the prompt", stdout)
	}
	if !strings.Contains(stdout, "cancelled") {
		t.Errorf("stdout = %q, want cancelled message", stdout)
	}
	got, _ := os.ReadFile(target)
	if string(got) != "old binary" {
		t.Errorf("declined update modified the binary: %q", got)
	}
}

func TestUpdateInstallsVerifiedBinary(t *testing.T) {
	isolateConfig(t)
	noProject(t)
	noTerminal(t)

	artifact := readUpdateFixture(t, "artifact.txt")
	startUpdateServer(t, updateServerConfig{
		tag:       "v1.1.0",
		binary:    artifact,
		signature: readUpdateFixture(t, "sig_rsa.asc"),
	})
	target := makeUpdateTarget(t)
	prepareUpdateTest(t, "1.0.0", string(readUpdateFixture(t, "key_rsa.asc")), target)

	stdout, stderr, code := run(t, "update", "--yes")
	if code != ExitOK {
		t.Fatalf("update --yes exit = %d (stderr: %s)", code, stderr)
	}
	if !strings.Contains(stdout, "updated coon to v1.1.0") {
		t.Errorf("stdout = %q, want success line", stdout)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(artifact) {
		t.Errorf("target content = %q, want verified artifact", got)
	}
}

func TestUpdateForceReinstallsSameVersion(t *testing.T) {
	isolateConfig(t)
	noProject(t)
	noTerminal(t)

	artifact := readUpdateFixture(t, "artifact.txt")
	startUpdateServer(t, updateServerConfig{
		tag:       "v1.1.0",
		binary:    artifact,
		signature: readUpdateFixture(t, "sig_ed25519.asc"),
	})
	target := makeUpdateTarget(t)
	prepareUpdateTest(t, "1.1.0", string(readUpdateFixture(t, "key_ed25519.asc")), target)

	_, stderr, code := run(t, "update", "--force", "--yes")
	if code != ExitOK {
		t.Fatalf("update --force --yes exit = %d (stderr: %s)", code, stderr)
	}
	got, _ := os.ReadFile(target)
	if string(got) != string(artifact) {
		t.Errorf("force update did not reinstall the binary: %q", got)
	}
}

func TestUpdateRejectsChecksumMismatch(t *testing.T) {
	isolateConfig(t)
	noProject(t)
	noTerminal(t)

	artifact := readUpdateFixture(t, "artifact.txt")
	name, _ := update.TargetAssetName(runtime.GOOS, runtime.GOARCH)
	badChecksums := strings.Repeat("0", 64) + "  " + name + "\n"
	startUpdateServer(t, updateServerConfig{
		tag:           "v1.1.0",
		binary:        artifact,
		checksumsText: badChecksums,
		signature:     readUpdateFixture(t, "sig_rsa.asc"),
	})
	target := makeUpdateTarget(t)
	prepareUpdateTest(t, "1.0.0", string(readUpdateFixture(t, "key_rsa.asc")), target)

	_, stderr, code := run(t, "update", "--yes")
	if code == ExitOK {
		t.Fatal("update succeeded with a mismatched checksum")
	}
	if !strings.Contains(stderr, "checksum mismatch") {
		t.Errorf("stderr = %q, want checksum mismatch", stderr)
	}
	got, _ := os.ReadFile(target)
	if string(got) != "old binary" {
		t.Errorf("failed checksum still modified the binary: %q", got)
	}
}

func TestUpdateRejectsBadSignature(t *testing.T) {
	isolateConfig(t)
	noProject(t)
	noTerminal(t)

	// Checksum matches the served bytes, but the signature is for other bytes.
	tampered := []byte("tampered binary contents")
	startUpdateServer(t, updateServerConfig{
		tag:       "v1.1.0",
		binary:    tampered,
		signature: readUpdateFixture(t, "sig_rsa.asc"),
	})
	target := makeUpdateTarget(t)
	prepareUpdateTest(t, "1.0.0", string(readUpdateFixture(t, "key_rsa.asc")), target)

	_, stderr, code := run(t, "update", "--yes")
	if code == ExitOK {
		t.Fatal("update succeeded with a bad signature")
	}
	if !strings.Contains(stderr, "signature") {
		t.Errorf("stderr = %q, want signature failure", stderr)
	}
	got, _ := os.ReadFile(target)
	if string(got) != "old binary" {
		t.Errorf("failed signature still modified the binary: %q", got)
	}
}

func TestUpdateRequiresConfiguredKey(t *testing.T) {
	isolateConfig(t)
	noProject(t)
	noTerminal(t)

	artifact := readUpdateFixture(t, "artifact.txt")
	startUpdateServer(t, updateServerConfig{
		tag:       "v1.1.0",
		binary:    artifact,
		signature: readUpdateFixture(t, "sig_rsa.asc"),
	})
	target := makeUpdateTarget(t)
	prepareUpdateTest(t, "1.0.0", "", target)

	_, stderr, code := run(t, "update", "--yes")
	if code == ExitOK {
		t.Fatal("update succeeded without a pinned public key")
	}
	if !strings.Contains(stderr, "public key is not configured") {
		t.Errorf("stderr = %q, want configuration error", stderr)
	}
}

func TestUpdateRequiresSignatureAsset(t *testing.T) {
	isolateConfig(t)
	noProject(t)
	noTerminal(t)

	artifact := readUpdateFixture(t, "artifact.txt")
	startUpdateServer(t, updateServerConfig{
		tag:          "v1.1.0",
		binary:       artifact,
		omitSigAsset: true,
	})
	target := makeUpdateTarget(t)
	prepareUpdateTest(t, "1.0.0", string(readUpdateFixture(t, "key_rsa.asc")), target)

	_, stderr, code := run(t, "update", "--yes")
	if code == ExitOK {
		t.Fatal("update succeeded without a signature asset")
	}
	if !strings.Contains(stderr, "no signature asset") {
		t.Errorf("stderr = %q, want missing signature error", stderr)
	}
}
