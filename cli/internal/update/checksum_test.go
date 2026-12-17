package update

import (
	"strings"
	"testing"
)

func TestParseChecksums(t *testing.T) {
	data := []byte("release artifact\n")
	sum := Checksum(data)
	manifest := "# generated\n" + sum + "  coon-linux-amd64\n" +
		strings.Repeat("a", 64) + " *coon-windows-amd64.exe\r\n\n"
	got, err := ParseChecksums(manifest)
	if err != nil {
		t.Fatalf("ParseChecksums: %v", err)
	}
	if got["coon-linux-amd64"] != sum {
		t.Errorf("linux checksum = %q, want %q", got["coon-linux-amd64"], sum)
	}
	if got["coon-windows-amd64.exe"] != strings.Repeat("a", 64) {
		t.Errorf("windows checksum = %q", got["coon-windows-amd64.exe"])
	}
}

func TestParseChecksumsErrors(t *testing.T) {
	for _, manifest := range []string{"", "onlyonefield", "zzzz  file", "abc  file"} {
		if _, err := ParseChecksums(manifest); err == nil {
			t.Errorf("ParseChecksums(%q) unexpectedly succeeded", manifest)
		}
	}
}

func TestVerifyChecksum(t *testing.T) {
	data := []byte("release artifact\n")
	if err := VerifyChecksum(data, Checksum(data)); err != nil {
		t.Errorf("VerifyChecksum valid: %v", err)
	}
	if err := VerifyChecksum(data, Checksum([]byte("tampered\n"))); err == nil {
		t.Error("VerifyChecksum accepted a different digest")
	}
}
