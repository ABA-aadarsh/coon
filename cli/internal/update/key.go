package update

import _ "embed"

// ReleasePublicKeyPath is the canonical home of the release-signing public
// key. The install scripts fetch the same file from the main branch and the
// release workflow uploads it as an asset, so it is the one place to update
// when the signing key rotates.
const ReleasePublicKeyPath = "cli/internal/update/release-key.asc"

//go:embed release-key.asc
var embeddedReleaseKey string

// ReleasePublicKey returns the armored GPG public key pinned into the binary.
// It returns an empty string until the owner replaces the placeholder file
// with the export of the release-signing public key.
func ReleasePublicKey() string {
	if !hasPGPArmor(embeddedReleaseKey) {
		return ""
	}
	return embeddedReleaseKey
}

func hasPGPArmor(s string) bool {
	for i := 0; i+len("-----BEGIN PGP ") <= len(s); i++ {
		if s[i:i+len("-----BEGIN PGP ")] == "-----BEGIN PGP " {
			return true
		}
	}
	return false
}
