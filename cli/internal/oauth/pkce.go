package oauth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
)

const (
	// stateBytes is the entropy behind an oauth state value (32 bytes → 43
	// base64url chars).
	stateBytes = 32
	// verifierLen is the RFC 7636 code verifier length the CLI uses (the spec
	// allows 43–128 characters).
	verifierLen = 43
	// verifierAlphabet is the RFC 7636 unreserved character set.
	verifierAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-._~"
)

// NewState returns 32 cryptographically random bytes as unpadded base64url, the
// CSRF state for one login attempt (43 characters).
func NewState() (string, error) {
	buf := make([]byte, stateBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate oauth state: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// NewVerifier returns a 43-character PKCE code verifier drawn uniformly from
// the RFC 7636 unreserved set [A-Za-z0-9-._~].
func NewVerifier() (string, error) {
	// 4*66 = 264 is the largest multiple of the alphabet size that fits in a
	// byte, so rejection sampling above it keeps every character equiprobable.
	const cutoff = 264
	out := make([]byte, 0, verifierLen)
	buf := make([]byte, verifierLen)
	for len(out) < verifierLen {
		if _, err := rand.Read(buf); err != nil {
			return "", fmt.Errorf("generate code verifier: %w", err)
		}
		for _, b := range buf {
			if int(b) >= cutoff {
				continue
			}
			out = append(out, verifierAlphabet[int(b)%len(verifierAlphabet)])
			if len(out) == verifierLen {
				break
			}
		}
	}
	return string(out), nil
}

// Challenge returns base64url(SHA-256(verifier)) without padding, the S256 PKCE
// challenge (RFC 7636, plans/03-encryption.md).
func Challenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}
