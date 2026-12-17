package update

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"strings"
)

// ParseChecksums parses a sha256sum-style manifest ("<hex>  <filename>") into
// filename -> lowercase hex digest. Blank lines and comment lines are skipped;
// the optional "*" binary-mode marker accepted by sha256sum is tolerated.
func ParseChecksums(manifest string) (map[string]string, error) {
	out := make(map[string]string)
	for _, line := range strings.Split(strings.ReplaceAll(manifest, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return nil, fmt.Errorf("malformed checksum line %q", line)
		}
		sum := strings.ToLower(fields[0])
		if len(sum) != sha256.Size*2 {
			return nil, fmt.Errorf("malformed sha256 digest %q", fields[0])
		}
		if _, err := hex.DecodeString(sum); err != nil {
			return nil, fmt.Errorf("malformed sha256 digest %q", fields[0])
		}
		name := strings.TrimPrefix(fields[1], "*")
		out[name] = sum
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("checksum manifest is empty")
	}
	return out, nil
}

// Checksum returns the lowercase hex SHA256 digest of data.
func Checksum(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// VerifyChecksum checks data against the expected hex digest from the release
// checksum manifest.
func VerifyChecksum(data []byte, expected string) error {
	got := Checksum(data)
	want := strings.ToLower(strings.TrimSpace(expected))
	if subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
		return fmt.Errorf("checksum mismatch: got %s, want %s", got, want)
	}
	return nil
}
