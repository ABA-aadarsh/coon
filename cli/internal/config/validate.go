package config

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// namePattern is the spec-locked name grammar from plans/08-cli-config.md.
// Project and environment names in .coon reuse it, so it is exported through
// ValidateName rather than duplicated.
var namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// ValidateName reports whether name matches the registry name grammar
// ^[a-z0-9][a-z0-9_-]{0,31}$.
func ValidateName(name string) error {
	if namePattern.MatchString(name) {
		return nil
	}
	return fmt.Errorf("invalid name %q: must match %s", name, namePattern.String())
}

// ValidateURL checks a server URL against the spec rule — https is required
// unless the host is 127.0.0.1 or localhost (any port) — and returns the
// canonical form with trailing slashes removed.
//
// Embedded credentials, queries and fragments are rejected: the registry is
// plain text on disk and must never carry secrets.
func ValidateURL(raw string) (string, error) {
	if raw == "" {
		return "", errors.New("invalid server url: empty")
	}
	if strings.TrimSpace(raw) != raw {
		return "", fmt.Errorf("invalid server url %q: must not have leading or trailing spaces", raw)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("invalid server url %q: %w", raw, err)
	}
	if u.Hostname() == "" {
		return "", fmt.Errorf("invalid server url %q: missing host", raw)
	}
	if u.User != nil {
		return "", fmt.Errorf("invalid server url %q: must not embed credentials", raw)
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("invalid server url %q: must not contain a query or fragment", raw)
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !isLocalHost(u.Hostname()) {
			return "", fmt.Errorf("invalid server url %q: http is only allowed for 127.0.0.1 or localhost", raw)
		}
	default:
		return "", fmt.Errorf("invalid server url %q: scheme must be https (http is allowed for 127.0.0.1 or localhost)", raw)
	}
	return trimTrailingSlash(raw), nil
}

// isLocalHost is the dev allowance from plans/08-cli-config.md.
func isLocalHost(host string) bool {
	return host == "127.0.0.1" || strings.EqualFold(host, "localhost")
}

// trimTrailingSlash removes trailing slashes from the path part only, so a
// bare "https://" is never mangled into "https:".
func trimTrailingSlash(raw string) string {
	scheme, rest := "", raw
	if i := strings.Index(raw, "://"); i >= 0 {
		scheme, rest = raw[:i+3], raw[i+3:]
	}
	return scheme + strings.TrimRight(rest, "/")
}
