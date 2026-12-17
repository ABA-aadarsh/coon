package update

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return data
}

func TestVerifyDetachedSignatureFixtures(t *testing.T) {
	data := readFixture(t, "artifact.txt")
	for _, algo := range []string{"rsa", "ed25519", "ecdsa", "subkey"} {
		t.Run(algo, func(t *testing.T) {
			key := string(readFixture(t, "key_"+algo+".asc"))
			sig := readFixture(t, "sig_"+algo+".asc")
			if err := VerifyDetachedSignature(data, sig, key); err != nil {
				t.Fatalf("VerifyDetachedSignature(%s): %v", algo, err)
			}
		})
	}
}

func TestVerifyDetachedSignatureRejectsTampering(t *testing.T) {
	data := readFixture(t, "artifact.txt")
	key := string(readFixture(t, "key_rsa.asc"))
	sig := readFixture(t, "sig_rsa.asc")

	tamperedData := append([]byte{}, data...)
	tamperedData[0] = 'C'
	if err := VerifyDetachedSignature(tamperedData, sig, key); err == nil {
		t.Error("tampered data passed signature verification")
	}

	tamperedSig := append([]byte{}, sig...)
	// Flip one base64 character in the signature body (after the blank line
	// separating armor headers from data).
	lines := strings.Split(string(tamperedSig), "\n")
	blank := -1
	for i, line := range lines {
		if strings.TrimSpace(line) == "" {
			blank = i
			break
		}
	}
	if blank < 0 || blank+1 >= len(lines) || lines[blank+1] == "" {
		t.Fatal("signature fixture has no armor body")
	}
	line := []byte(lines[blank+1])
	if line[0] == 'A' {
		line[0] = 'B'
	} else {
		line[0] = 'A'
	}
	lines[blank+1] = string(line)
	tamperedSig = []byte(strings.Join(lines, "\n"))
	if err := VerifyDetachedSignature(data, tamperedSig, key); err == nil {
		t.Error("tampered signature passed verification")
	}

	wrongKey := string(readFixture(t, "key_ed25519.asc"))
	if err := VerifyDetachedSignature(data, sig, wrongKey); err == nil {
		t.Error("signature verified under the wrong key")
	}
}

func TestVerifyDetachedSignatureRejectsPlaceholderKey(t *testing.T) {
	data := readFixture(t, "artifact.txt")
	sig := readFixture(t, "sig_rsa.asc")
	if err := VerifyDetachedSignature(data, sig, "not an armored key\n"); err == nil {
		t.Error("non-key input passed verification")
	}
}

func TestReleasePublicKeyPlaceholderIsDetected(t *testing.T) {
	// Until the owner replaces the placeholder, ReleasePublicKey must return
	// empty so the update command fails closed with a clear message.
	if key := ReleasePublicKey(); key != "" && !strings.Contains(key, "-----BEGIN PGP PUBLIC KEY BLOCK-----") {
		t.Errorf("ReleasePublicKey returned non-armored content: %q", key)
	}
}
