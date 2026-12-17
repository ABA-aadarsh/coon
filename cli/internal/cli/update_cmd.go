package cli

import (
	"bufio"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/coon/cli/internal/update"
	"github.com/coon/cli/internal/version"
)

// Seams for the update command so tests can point at a httptest GitHub-like
// server, a temp binary, and a test signing key without touching the network
// or the real executable. Production values are fixed at package init.
var (
	updateAPIBaseURL     = update.DefaultAPIBaseURL
	updateRepository     = update.DefaultRepository
	updateHTTPClient     = &http.Client{Timeout: 60 * time.Second}
	updatePublicKey      = update.ReleasePublicKey
	updateExecutablePath = os.Executable
)

type updateOptions struct {
	check bool
	force bool
	yes   bool
}

// newUpdateCmd builds `coon update`: check GitHub releases, show release notes,
// confirm, download for this OS/arch, verify SHA256 + GPG signature, replace
// the running binary.
func newUpdateCmd() *cobra.Command {
	var opts updateOptions
	cmd := &cobra.Command{
		Use:   "update",
		Short: "Check for and install the latest coon release",
		Long: "Check GitHub releases for a newer coon version. With no flags, show\n" +
			"the release notes, ask for confirmation, download the binary for this\n" +
			"platform, verify its SHA256 checksum and GPG signature, and replace the\n" +
			"current executable. --check only reports; --force reinstalls even when\n" +
			"already on the latest release; --yes skips the confirmation prompt.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runUpdate(cmd, opts)
		},
	}
	flags := cmd.Flags()
	flags.BoolVar(&opts.check, "check", false, "only check whether an update is available")
	flags.BoolVar(&opts.force, "force", false, "reinstall even if already on the latest version")
	flags.BoolVar(&opts.yes, "yes", false, "skip the confirmation prompt")
	return cmd
}

func runUpdate(cmd *cobra.Command, opts updateOptions) error {
	out := cmd.OutOrStdout()
	current := version.Version
	userAgent := "coon/" + current

	rel, err := update.FetchLatestRelease(cmd.Context(), updateHTTPClient, updateAPIBaseURL, updateRepository, userAgent)
	if err != nil {
		return failure(err)
	}
	newer, err := update.IsNewer(current, rel.TagName)
	if err != nil {
		return failure(err)
	}

	if opts.check {
		fmt.Fprintf(out, "current: %s\n", current)
		fmt.Fprintf(out, "latest: %s\n", rel.TagName)
		if newer {
			fmt.Fprintf(out, "update available: %s -> %s\n", current, rel.TagName)
			if rel.HTMLURL != "" {
				fmt.Fprintf(out, "release: %s\n", rel.HTMLURL)
			}
		} else {
			fmt.Fprintf(out, "coon is up to date (%s)\n", current)
		}
		return nil
	}

	if !newer && !opts.force {
		fmt.Fprintf(out, "coon is up to date (%s)\n", current)
		return nil
	}

	if newer {
		fmt.Fprintf(out, "update available: %s -> %s\n", current, rel.TagName)
	} else {
		fmt.Fprintf(out, "already on %s; reinstalling %s\n", current, rel.TagName)
	}
	if notes := strings.TrimSpace(rel.Body); notes != "" {
		fmt.Fprintf(out, "release notes (%s):\n%s\n", rel.TagName, notes)
	}
	if rel.HTMLURL != "" {
		fmt.Fprintf(out, "release: %s\n", rel.HTMLURL)
	}

	if !opts.yes {
		if opts.force && !newer {
			fmt.Fprintf(out, "reinstall coon %s? [y/N] ", rel.TagName)
		} else {
			fmt.Fprintf(out, "update coon %s to %s? [y/N] ", current, rel.TagName)
		}
		if !confirmUpdate() {
			fmt.Fprintln(out, "update cancelled")
			return nil
		}
	}

	assetName, err := update.TargetAssetName(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		return failure(err)
	}
	binaryAsset, ok := rel.AssetByName(assetName)
	if !ok {
		return failure(fmt.Errorf("release %s has no asset %s", rel.TagName, assetName))
	}
	checksumsAsset, ok := rel.AssetByName(update.ChecksumsAsset)
	if !ok {
		return failure(fmt.Errorf("release %s has no %s asset", rel.TagName, update.ChecksumsAsset))
	}
	sigAsset, ok := rel.AssetByName(assetName + ".asc")
	if !ok {
		return failure(fmt.Errorf("release %s has no signature asset %s", rel.TagName, assetName+".asc"))
	}
	key := updatePublicKey()
	if key == "" {
		return failure(fmt.Errorf("release public key is not configured (replace %s with the release-signing public key)", update.ReleasePublicKeyPath))
	}

	checksumsData, err := update.Download(cmd.Context(), updateHTTPClient, checksumsAsset.BrowserDownloadURL, userAgent)
	if err != nil {
		return failure(err)
	}
	checksums, err := update.ParseChecksums(string(checksumsData))
	if err != nil {
		return failure(fmt.Errorf("verify checksums: %w", err))
	}
	expected, ok := checksums[assetName]
	if !ok {
		return failure(fmt.Errorf("%s has no entry for %s", update.ChecksumsAsset, assetName))
	}

	binaryData, err := update.Download(cmd.Context(), updateHTTPClient, binaryAsset.BrowserDownloadURL, userAgent)
	if err != nil {
		return failure(err)
	}
	if err := update.VerifyChecksum(binaryData, expected); err != nil {
		return failure(fmt.Errorf("verify %s: %w", assetName, err))
	}
	sigData, err := update.Download(cmd.Context(), updateHTTPClient, sigAsset.BrowserDownloadURL, userAgent)
	if err != nil {
		return failure(err)
	}
	if err := update.VerifyDetachedSignature(binaryData, sigData, key); err != nil {
		return failure(fmt.Errorf("verify %s signature: %w", assetName, err))
	}

	target, err := updateExecutablePath()
	if err != nil {
		return failure(fmt.Errorf("locate current executable: %w", err))
	}
	if resolved, err := filepath.EvalSymlinks(target); err == nil {
		target = resolved
	}
	if err := update.ReplaceExecutable(target, binaryData); err != nil {
		return failure(err)
	}
	fmt.Fprintf(out, "updated coon to %s (%s)\n", rel.TagName, target)
	return nil
}

// confirmUpdate reads one y/yes answer from the shared stdin seam used by init.
func confirmUpdate() bool {
	scanner := bufio.NewScanner(stdinReader)
	if !scanner.Scan() {
		return false
	}
	answer := strings.ToLower(strings.TrimSpace(scanner.Text()))
	return answer == "y" || answer == "yes"
}
