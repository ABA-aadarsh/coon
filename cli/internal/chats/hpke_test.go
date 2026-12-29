package chats

import (
	"bytes"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/hex"
	"strings"
	"testing"
)

// mustHex decodes a hex string, ignoring whitespace/newlines from RFC listings.
func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	clean := strings.Map(func(r rune) rune {
		switch r {
		case ' ', '\n', '\r', '\t':
			return -1
		}
		return r
	}, s)
	raw, err := hex.DecodeString(clean)
	if err != nil {
		t.Fatalf("bad hex fixture: %v", err)
	}
	return raw
}

// TestHPKE_RFC9180_AppendixA1_1 runs the official RFC 9180 Appendix A.1.1
// Base-mode vector for DHKEM(X25519, HKDF-SHA256)/HKDF-SHA256/AES-128-GCM
// through the same parameterised code path as the production suite. The RFC
// has no Appendix A vector for the production AES-256-GCM suite (aead_id 2
// with X25519); this vector proves the DHKEM, labelled KDF, key schedule and
// single-shot AEAD wiring are interoperable, and the production suite tests
// below cover AES-256-GCM.
func TestHPKE_RFC9180_AppendixA1_1(t *testing.T) {
	suite := hpkeSuite{kemID: 0x0020, kdfID: 0x0001, aeadID: 0x0001, nk: 16}
	info := mustHex(t, `4f6465206f6e2061204772656369616e2055726e`)

	ikmE := mustHex(t, `7268600d403fce431561aef583ee1613527cff655c1343f29812e66706df3234`)
	wantPKEm := mustHex(t, `37fda3567bdbd628e88668c3c8d7e97d1d1253b6d4ea6d44c150f741f1bf4431`)
	wantSKEm := mustHex(t, `52c4a758a802cd8b936eceea314432798d5baf2d7e9235dc084ab1b9cfa2f736`)

	skE, pkEm, err := deriveKeyPairX25519(ikmE)
	if err != nil {
		t.Fatalf("derive ephemeral key: %v", err)
	}
	if got := skE.Bytes(); !bytes.Equal(got, wantSKEm) {
		t.Errorf("DeriveKeyPair(skE) = %x, want %x", got, wantSKEm)
	}
	if !bytes.Equal(pkEm, wantPKEm) {
		t.Errorf("DeriveKeyPair(pkEm) = %x, want %x", pkEm, wantPKEm)
	}

	ikmR := mustHex(t, `6db9df30aa07dd42ee5e8181afdb977e538f5e1fec8a06223f33f7013e525037`)
	wantPKRm := mustHex(t, `3948cfe0ad1ddb695d780e59077195da6c56506b027329794ab02bca80815c4d`)
	wantSKRm := mustHex(t, `4612c550263fc8ad58375df3f557aac531d26850903e55a9f23f21d8534e8ac8`)

	skR, pkRm, err := deriveKeyPairX25519(ikmR)
	if err != nil {
		t.Fatalf("derive recipient key: %v", err)
	}
	if got := skR.Bytes(); !bytes.Equal(got, wantSKRm) {
		t.Errorf("DeriveKeyPair(skR) = %x, want %x", got, wantSKRm)
	}
	if !bytes.Equal(pkRm, wantPKRm) {
		t.Errorf("DeriveKeyPair(pkRm) = %x, want %x", pkRm, wantPKRm)
	}

	wantEnc := mustHex(t, `37fda3567bdbd628e88668c3c8d7e97d1d1253b6d4ea6d44c150f741f1bf4431`)
	wantShared := mustHex(t, `fe0e18c9f024ce43799ae393c7e8fe8fce9d218875e8227b0187c04e7d2ea1fc`)

	enc, shared, err := encapWith(skE, pkRm)
	if err != nil {
		t.Fatalf("encap: %v", err)
	}
	if !bytes.Equal(enc, wantEnc) {
		t.Errorf("enc = %x, want %x", enc, wantEnc)
	}
	if !bytes.Equal(shared, wantShared) {
		t.Errorf("shared_secret = %x, want %x", shared, wantShared)
	}

	wantKey := mustHex(t, `4531685d41d65f03dc48f6b8302c05b0`)
	wantBaseNonce := mustHex(t, `56d890e5accaaf011cff4b7d`)
	key, baseNonce, err := keySchedule(suite, shared, info)
	if err != nil {
		t.Fatalf("key schedule: %v", err)
	}
	if !bytes.Equal(key, wantKey) {
		t.Errorf("key = %x, want %x", key, wantKey)
	}
	if !bytes.Equal(baseNonce, wantBaseNonce) {
		t.Errorf("base_nonce = %x, want %x", baseNonce, wantBaseNonce)
	}

	pt := mustHex(t, `4265617574792069732074727574682c20747275746820626561757479`)
	aad := mustHex(t, `436f756e742d30`)
	wantCT := mustHex(t, `
		f938558b5d72f1a23810b4be2ab4f84331acc02fc97babc53a52ae8218a355a9
		6d8770ac83d07bea87e13c512a`)

	sealed, err := sealBaseWithEphemeral(suite, skE, pkRm, info, aad, pt)
	if err != nil {
		t.Fatalf("seal: %v", err)
	}
	wantSealed := append(append([]byte{}, wantEnc...), wantCT...)
	if !bytes.Equal(sealed, wantSealed) {
		t.Errorf("seal output = %x, want %x", sealed, wantSealed)
	}

	opened, err := openBase(suite, skR, enc, info, aad, wantCT)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if !bytes.Equal(opened, pt) {
		t.Errorf("opened = %x, want %x", opened, pt)
	}
}

// TestHPKE_ProductionSuiteRoundTripAndFailures exercises the production
// X25519/HKDF-SHA256/AES-256-GCM suite: round trip, wrong recipient, tampered
// ciphertext/encapsulation, wrong info/aad, low-order public keys and fresh
// randomness per seal.
func TestHPKE_ProductionSuiteRoundTripAndFailures(t *testing.T) {
	alice, err := GenerateIdentity(rand.Reader)
	if err != nil {
		t.Fatalf("alice keys: %v", err)
	}
	bob, err := GenerateIdentity(rand.Reader)
	if err != nil {
		t.Fatalf("bob keys: %v", err)
	}
	info := HPKEInfo("room-1", "msg-1", "alice", alice.SIDString, "bob", bob.HPKEPub)
	aad := HPKEAAD("room-1", "msg-1", "alice", alice.SIDString, "bob", 0)
	plaintext := []byte("secret credential value")

	sealed, err := SealBase(bob.HPKEPub, info, aad, plaintext)
	if err != nil {
		t.Fatalf("SealBase: %v", err)
	}
	if wantLen := hpkeNenc + len(plaintext) + hpkeNt; len(sealed) != wantLen {
		t.Fatalf("sealed length = %d, want %d", len(sealed), wantLen)
	}
	opened, err := OpenBase(bob.HPKEPriv, sealed, info, aad)
	if err != nil {
		t.Fatalf("OpenBase: %v", err)
	}
	if !bytes.Equal(opened, plaintext) {
		t.Errorf("plaintext = %q, want %q", opened, plaintext)
	}

	// Fresh randomness per seal: two seals of the same plaintext differ.
	sealedAgain, err := SealBase(bob.HPKEPub, info, aad, plaintext)
	if err != nil {
		t.Fatalf("second SealBase: %v", err)
	}
	if bytes.Equal(sealed, sealedAgain) {
		t.Error("two seals produced identical bytes; ephemeral key was reused")
	}

	// Wrong recipient cannot open.
	if _, err := OpenBase(alice.HPKEPriv, sealed, info, aad); err == nil {
		t.Error("wrong recipient opened the ciphertext")
	}

	// Tampering every region fails closed.
	tamperCT := append([]byte(nil), sealed...)
	tamperCT[len(tamperCT)-1] ^= 0x01
	if _, err := OpenBase(bob.HPKEPriv, tamperCT, info, aad); err == nil {
		t.Error("tampered ciphertext tag was accepted")
	}
	tamperEnc := append([]byte(nil), sealed...)
	tamperEnc[0] ^= 0x01
	if _, err := OpenBase(bob.HPKEPriv, tamperEnc, info, aad); err == nil {
		t.Error("tampered encapsulation was accepted")
	}
	// Wrong info / aad are bound through the key schedule and AEAD.
	if _, err := OpenBase(bob.HPKEPriv, sealed, append(info, 0), aad); err == nil {
		t.Error("wrong info was accepted")
	}
	if _, err := OpenBase(bob.HPKEPriv, sealed, info, append(aad, 0)); err == nil {
		t.Error("wrong aad was accepted")
	}
	if _, err := OpenBase(bob.HPKEPriv, sealed[:hpkeNenc+hpkeNt-1], info, aad); err == nil {
		t.Error("truncated ciphertext was accepted")
	}

	// Low-order / invalid recipient public keys must be rejected.
	var zeroKey [32]byte
	if _, err := SealBase(zeroKey[:], info, aad, plaintext); err == nil {
		t.Error("all-zero X25519 public key was accepted")
	}
	if _, err := SealBase([]byte{1, 2, 3}, info, aad, plaintext); err == nil {
		t.Error("short X25519 public key was accepted")
	}
}

func TestHPKE_OpenBaseShortInput(t *testing.T) {
	id, err := GenerateIdentity(rand.Reader)
	if err != nil {
		t.Fatalf("keys: %v", err)
	}
	if _, err := OpenBase(id.HPKEPriv, []byte{1, 2, 3}, nil, nil); err == nil {
		t.Error("short sealed input was accepted")
	}
	if _, err := openBase(productionSuite, nil, make([]byte, 32), nil, nil, make([]byte, 16)); err == nil {
		t.Error("nil recipient key was accepted")
	}
	var k [32]byte
	badEnc := append(make([]byte, 0), k[:]...)
	if _, err := openBase(productionSuite, id.HPKEPriv, badEnc, nil, nil, make([]byte, 16)); err == nil {
		t.Error("zero encapsulation key was accepted")
	}
	_ = ecdh.X25519()
}
