package oauth

import (
	"regexp"
	"testing"
)

var (
	stateRE    = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)
	verifierRE = regexp.MustCompile(`^[A-Za-z0-9\-._~]{43}$`)
)

func TestNewState(t *testing.T) {
	first, err := NewState()
	if err != nil {
		t.Fatalf("NewState: %v", err)
	}
	if !stateRE.MatchString(first) {
		t.Errorf("state %q is not 43 unpadded base64url characters", first)
	}
	second, err := NewState()
	if err != nil {
		t.Fatalf("NewState: %v", err)
	}
	if second == first {
		t.Error("two states were identical; randomness is broken")
	}
}

func TestNewVerifier(t *testing.T) {
	seen := make(map[string]bool, 32)
	for i := 0; i < 32; i++ {
		verifier, err := NewVerifier()
		if err != nil {
			t.Fatalf("NewVerifier: %v", err)
		}
		if !verifierRE.MatchString(verifier) {
			t.Fatalf("verifier %q is not 43 RFC 7636 unreserved characters", verifier)
		}
		if seen[verifier] {
			t.Fatalf("verifier %q repeated; randomness is broken", verifier)
		}
		seen[verifier] = true
	}
}

func TestChallengeRFC7636Vector(t *testing.T) {
	// RFC 7636 appendix B. NOTE: the wave brief quoted
	// "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSistcQU" for this verifier, but the
	// RFC's own octet sequence ([19, 211, 30, 150, ...]) encodes to the value
	// below. Verified against the RFC text; the brief's tail is wrong.
	const verifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	const want = "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"
	if got := Challenge(verifier); got != want {
		t.Errorf("Challenge(%q) = %q, want %q", verifier, got, want)
	}
}
