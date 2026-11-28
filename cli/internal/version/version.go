// Package version holds the CLI version string.
package version

// Version is the CLI version reported by `coon --version`.
//
// It is an ldflags injection point; the default is used for local builds.
//
//	-ldflags "-X github.com/coon/cli/internal/version.Version=<semver>"
var Version = "dev"
