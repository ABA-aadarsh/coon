// Package version holds the CLI build metadata.
package version

// Version is the CLI version reported by `coon --version` and `coon version`.
//
// It is an ldflags injection point; the default is used for local builds.
//
//	-ldflags "-X github.com/coon/cli/internal/version.Version=<semver>"
var Version = "dev"

// Commit is the short git commit the binary was built from. It is injected at
// release-build time and may be empty for local builds.
var Commit = ""

// BuildDate is the UTC build date (YYYY-MM-DD) of the binary. It is injected
// at release-build time and may be empty for local builds.
var BuildDate = ""
