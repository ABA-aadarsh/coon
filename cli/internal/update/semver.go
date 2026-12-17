package update

import (
	"fmt"
	"strconv"
	"strings"
)

// Semver is a parsed semantic version. Build metadata is accepted and ignored
// for precedence, as semver requires.
type Semver struct {
	Major int
	Minor int
	Patch int
	Pre   []string
}

// ParseSemver parses versions in the form [v]MAJOR.MINOR.PATCH[-PRERELEASE].
// A leading "v" is accepted because GitHub tags conventionally carry one.
func ParseSemver(raw string) (Semver, error) {
	original := raw
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "v")
	if before, _, ok := strings.Cut(s, "+"); ok {
		s = before
	}
	core := s
	pre := ""
	if before, after, ok := strings.Cut(s, "-"); ok {
		core = before
		pre = after
		if pre == "" {
			return Semver{}, fmt.Errorf("invalid version %q: empty prerelease", original)
		}
	}
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return Semver{}, fmt.Errorf("invalid version %q: want MAJOR.MINOR.PATCH", original)
	}
	nums := make([]int, 3)
	for i, part := range parts {
		if part == "" || (len(part) > 1 && part[0] == '0') {
			return Semver{}, fmt.Errorf("invalid version %q: bad numeric component %q", original, part)
		}
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 {
			return Semver{}, fmt.Errorf("invalid version %q: bad numeric component %q", original, part)
		}
		nums[i] = n
	}
	v := Semver{Major: nums[0], Minor: nums[1], Patch: nums[2]}
	if pre != "" {
		for _, id := range strings.Split(pre, ".") {
			if id == "" {
				return Semver{}, fmt.Errorf("invalid version %q: empty prerelease identifier", original)
			}
			for _, r := range id {
				if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '-') {
					return Semver{}, fmt.Errorf("invalid version %q: bad prerelease identifier %q", original, id)
				}
			}
			v.Pre = append(v.Pre, id)
		}
	}
	return v, nil
}

// CompareSemver returns -1 if a < b, 0 if a == b and 1 if a > b.
func CompareSemver(a, b string) (int, error) {
	va, err := ParseSemver(a)
	if err != nil {
		return 0, err
	}
	vb, err := ParseSemver(b)
	if err != nil {
		return 0, err
	}
	for _, pair := range [][2]int{{va.Major, vb.Major}, {va.Minor, vb.Minor}, {va.Patch, vb.Patch}} {
		if pair[0] < pair[1] {
			return -1, nil
		}
		if pair[0] > pair[1] {
			return 1, nil
		}
	}
	// A release outranks any prerelease with the same core version.
	switch {
	case len(va.Pre) == 0 && len(vb.Pre) == 0:
		return 0, nil
	case len(va.Pre) == 0:
		return 1, nil
	case len(vb.Pre) == 0:
		return -1, nil
	}
	for i := 0; i < len(va.Pre) && i < len(vb.Pre); i++ {
		if cmp := comparePrerelease(va.Pre[i], vb.Pre[i]); cmp != 0 {
			return cmp, nil
		}
	}
	switch {
	case len(va.Pre) < len(vb.Pre):
		return -1, nil
	case len(va.Pre) > len(vb.Pre):
		return 1, nil
	default:
		return 0, nil
	}
}

func comparePrerelease(a, b string) int {
	an, aErr := strconv.Atoi(a)
	bn, bErr := strconv.Atoi(b)
	switch {
	case aErr == nil && bErr == nil:
		if an < bn {
			return -1
		}
		if an > bn {
			return 1
		}
		return 0
	case aErr == nil:
		// Numeric identifiers always have lower precedence than alphanumeric.
		return -1
	case bErr == nil:
		return 1
	default:
		return strings.Compare(a, b)
	}
}

// IsNewer reports whether latest is a newer release than current. A local
// "dev" build (or any non-semver current value) is always treated as older so
// developers can move onto a release by running `coon update`.
func IsNewer(current, latest string) (bool, error) {
	if _, err := ParseSemver(latest); err != nil {
		return false, fmt.Errorf("latest release version: %w", err)
	}
	cur, err := ParseSemver(current)
	if err != nil {
		return true, nil
	}
	latestV, _ := ParseSemver(latest)
	return compareParsed(cur, latestV) < 0, nil
}

func compareParsed(a, b Semver) int {
	// CompareSemver already owns precedence; reuse it through the canonical
	// strings so the two entry points can never drift.
	cmp, _ := CompareSemver(formatSemver(a), formatSemver(b))
	return cmp
}

func formatSemver(v Semver) string {
	s := fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.Patch)
	if len(v.Pre) > 0 {
		s += "-" + strings.Join(v.Pre, ".")
	}
	return s
}
