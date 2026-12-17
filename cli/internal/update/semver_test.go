package update

import "testing"

func TestCompareSemver(t *testing.T) {
	tests := []struct {
		a, b string
		want int
	}{
		{"1.0.0", "1.0.0", 0},
		{"v1.0.0", "1.0.0", 0},
		{"1.0.0", "1.0.1", -1},
		{"1.1.0", "1.0.9", 1},
		{"2.0.0", "1.99.99", 1},
		{"1.0.0-rc1", "1.0.0", -1},
		{"1.0.0", "1.0.0-rc1", 1},
		{"1.0.0-rc1", "1.0.0-rc2", -1},
		{"1.0.0-2", "1.0.0-10", -1},
		{"1.0.0-rc10", "1.0.0-rc2", -1},
		{"1.0.0-alpha", "1.0.0-alpha.1", -1},
		{"1.0.0-1", "1.0.0-alpha", -1},
		{"1.0.0+build.1", "1.0.0+build.2", 0},
		{"1.0.0-rc.1", "1.0.0-rc.1", 0},
	}
	for _, tt := range tests {
		got, err := CompareSemver(tt.a, tt.b)
		if err != nil {
			t.Fatalf("CompareSemver(%q, %q): %v", tt.a, tt.b, err)
		}
		if got != tt.want {
			t.Errorf("CompareSemver(%q, %q) = %d, want %d", tt.a, tt.b, got, tt.want)
		}
	}
}

func TestParseSemverErrors(t *testing.T) {
	for _, raw := range []string{"", "dev", "1.0", "1.0.0.0", "1.a.0", "v1.0.0-", "1.0.0-rc..1", "1.0.0-rc_1"} {
		if _, err := ParseSemver(raw); err == nil {
			t.Errorf("ParseSemver(%q) unexpectedly succeeded", raw)
		}
	}
}

func TestIsNewer(t *testing.T) {
	tests := []struct {
		current, latest string
		want            bool
	}{
		{"1.0.0", "v1.1.0", true},
		{"v1.1.0", "v1.1.0", false},
		{"1.2.0", "v1.1.0", false},
		{"1.0.0-rc1", "v1.0.0", true},
		{"1.0.0", "v1.0.1-rc1", true},
		{"dev", "v1.0.0", true},
		{"unknown", "v1.0.0", true},
	}
	for _, tt := range tests {
		got, err := IsNewer(tt.current, tt.latest)
		if err != nil {
			t.Fatalf("IsNewer(%q, %q): %v", tt.current, tt.latest, err)
		}
		if got != tt.want {
			t.Errorf("IsNewer(%q, %q) = %v, want %v", tt.current, tt.latest, got, tt.want)
		}
	}
	if _, err := IsNewer("1.0.0", "not-a-version"); err == nil {
		t.Error("IsNewer with invalid latest unexpectedly succeeded")
	}
}
