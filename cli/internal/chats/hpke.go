package chats

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// RFC 9180 HPKE Base mode, single-shot, ciphersuite
// DHKEM(X25519, HKDF-SHA256) / HKDF-SHA256 / AES-256-GCM
// (kem_id 0x0020, kdf_id 0x0001, aead_id 0x0002).
//
// Implemented directly on Go standard-library primitives (crypto/ecdh,
// crypto/hkdf, crypto/aes, cipher.NewGCM) because no suitably small dependency
// fits the 10 MiB CLI size gate.
const (
	kemID  uint16 = 0x0020
	kdfID  uint16 = 0x0001
	aeadID uint16 = 0x0002

	hpkeModeBase     byte = 0x00
	hpkeNsecret           = 32
	hpkeNenc              = 32
	hpkeNpk               = 32
	hpkeNn                = 12
	hpkeNt                = 16
	hpkeVersionLabel      = "HPKE-v1"
)

// hpkeSuite parameterises the internals so the same code path can be verified
// against RFC 9180 Appendix A test vectors that use a different AEAD id.
type hpkeSuite struct {
	kemID  uint16
	kdfID  uint16
	aeadID uint16
	nk     int
}

// productionSuite is the only ciphersuite the protocol uses.
var productionSuite = hpkeSuite{kemID: kemID, kdfID: kdfID, aeadID: aeadID, nk: 32}

// sealBase seals plaintext to a raw 32-byte X25519 public key with fresh
// randomness. The returned bytes are enc(32) || ciphertext_with_tag.
func sealBase(suite hpkeSuite, rng io.Reader, pkR, info, aad, plaintext []byte) ([]byte, error) {
	if rng == nil {
		rng = rand.Reader
	}
	skE, err := ecdh.X25519().GenerateKey(rng)
	if err != nil {
		return nil, err
	}
	return sealBaseWithEphemeral(suite, skE, pkR, info, aad, plaintext)
}

// sealBaseWithEphemeral seals with a caller-supplied ephemeral key. Production
// code always passes a freshly generated key; tests use it to reproduce an RFC
// 9180 vector deterministically.
func sealBaseWithEphemeral(suite hpkeSuite, skE *ecdh.PrivateKey, pkR, info, aad, plaintext []byte) ([]byte, error) {
	enc, shared, err := encapWith(skE, pkR)
	if err != nil {
		return nil, err
	}
	key, baseNonce, err := keySchedule(suite, shared, info)
	if err != nil {
		return nil, err
	}
	aead, err := newAEAD(key)
	if err != nil {
		return nil, err
	}
	ct := aead.Seal(nil, baseNonce, plaintext, aad)
	out := make([]byte, 0, len(enc)+len(ct))
	out = append(out, enc...)
	out = append(out, ct...)
	return out, nil
}

// SealBase encrypts plaintext to a recipient's raw X25519 public key using the
// production suite, with a fresh ephemeral key and fresh randomness.
func SealBase(pkR, info, aad, plaintext []byte) ([]byte, error) {
	return sealBase(productionSuite, rand.Reader, pkR, info, aad, plaintext)
}

// openBase decapsulates enc with the recipient private key and opens the
// ciphertext part (which excludes enc). The returned plaintext is only
// trustworthy after authentication succeeds; every failure is an error.
func openBase(suite hpkeSuite, skR *ecdh.PrivateKey, enc, info, aad, ct []byte) ([]byte, error) {
	if skR == nil {
		return nil, errors.New("hpke: missing recipient key")
	}
	if len(enc) != hpkeNenc {
		return nil, errors.New("hpke: invalid encapsulated key length")
	}
	if len(ct) < hpkeNt {
		return nil, errors.New("hpke: ciphertext too short")
	}
	shared, err := decapWith(skR, enc)
	if err != nil {
		return nil, err
	}
	key, baseNonce, err := keySchedule(suite, shared, info)
	if err != nil {
		return nil, err
	}
	aead, err := newAEAD(key)
	if err != nil {
		return nil, err
	}
	return aead.Open(nil, baseNonce, ct, aad)
}

// OpenBase decrypts an HPKE ciphertext returned by SealBase. sealed is the full
// enc || ciphertext_with_tag output.
func OpenBase(skR *ecdh.PrivateKey, sealed, info, aad []byte) ([]byte, error) {
	if len(sealed) < hpkeNenc+hpkeNt {
		return nil, errors.New("hpke: sealed message too short")
	}
	return openBase(productionSuite, skR, sealed[:hpkeNenc], info, aad, sealed[hpkeNenc:])
}

// encapWith performs DHKEM Encap with a supplied ephemeral private key.
func encapWith(skE *ecdh.PrivateKey, pkR []byte) (enc, shared []byte, err error) {
	if len(pkR) != hpkeNpk {
		return nil, nil, errors.New("hpke: invalid recipient public key length")
	}
	pubR, err := ecdh.X25519().NewPublicKey(pkR)
	if err != nil {
		return nil, nil, err
	}
	dh, err := skE.ECDH(pubR)
	if err != nil {
		return nil, nil, err
	}
	enc = skE.PublicKey().Bytes()
	kemContext := make([]byte, 0, len(enc)+len(pkR))
	kemContext = append(kemContext, enc...)
	kemContext = append(kemContext, pkR...)
	shared, err = extractAndExpand(dh, kemContext)
	if err != nil {
		return nil, nil, err
	}
	return enc, shared, nil
}

// decapWith performs DHKEM Decap.
func decapWith(skR *ecdh.PrivateKey, enc []byte) ([]byte, error) {
	pubE, err := ecdh.X25519().NewPublicKey(enc)
	if err != nil {
		return nil, err
	}
	dh, err := skR.ECDH(pubE)
	if err != nil {
		return nil, err
	}
	pkRm := skR.PublicKey().Bytes()
	kemContext := make([]byte, 0, len(enc)+len(pkRm))
	kemContext = append(kemContext, enc...)
	kemContext = append(kemContext, pkRm...)
	return extractAndExpand(dh, kemContext)
}

// kemSuiteID is suite_id for the DHKEM labels: "KEM" || I2OSP(kem_id, 2).
var kemSuiteID = concat([]byte("KEM"), i2osp2(kemID))

// hpkeSuiteID returns suite_id for the HPKE key schedule labels.
func hpkeSuiteID(suite hpkeSuite) []byte {
	out := make([]byte, 0, 10)
	out = append(out, "HPKE"...)
	out = append(out, i2osp2(suite.kemID)...)
	out = append(out, i2osp2(suite.kdfID)...)
	out = append(out, i2osp2(suite.aeadID)...)
	return out
}

// extractAndExpand is DHKEM ExtractAndExpand with the fixed DHKEM KEM suite id.
func extractAndExpand(dh, kemContext []byte) ([]byte, error) {
	eaePRK, err := labeledExtract(kemSuiteID, nil, "eae_prk", dh)
	if err != nil {
		return nil, err
	}
	return labeledExpand(kemSuiteID, eaePRK, "shared_secret", kemContext, hpkeNsecret)
}

// keySchedule derives the AEAD key and base nonce for mode_base with empty psk
// and psk_id.
func keySchedule(suite hpkeSuite, sharedSecret, info []byte) (key, baseNonce []byte, err error) {
	suiteID := hpkeSuiteID(suite)
	pskIDHash, err := labeledExtract(suiteID, nil, "psk_id_hash", nil)
	if err != nil {
		return nil, nil, err
	}
	infoHash, err := labeledExtract(suiteID, nil, "info_hash", info)
	if err != nil {
		return nil, nil, err
	}
	context := make([]byte, 0, 1+len(pskIDHash)+len(infoHash))
	context = append(context, hpkeModeBase)
	context = append(context, pskIDHash...)
	context = append(context, infoHash...)
	secret, err := labeledExtract(suiteID, sharedSecret, "secret", nil)
	if err != nil {
		return nil, nil, err
	}
	key, err = labeledExpand(suiteID, secret, "key", context, suite.nk)
	if err != nil {
		return nil, nil, err
	}
	baseNonce, err = labeledExpand(suiteID, secret, "base_nonce", context, hpkeNn)
	if err != nil {
		return nil, nil, err
	}
	return key, baseNonce, nil
}

// labeledExtract implements LabeledExtract(salt, label, ikm) for HKDF-SHA256.
func labeledExtract(suiteID, salt []byte, label string, ikm []byte) ([]byte, error) {
	labeledIKM := make([]byte, 0, len(hpkeVersionLabel)+len(suiteID)+len(label)+len(ikm))
	labeledIKM = append(labeledIKM, hpkeVersionLabel...)
	labeledIKM = append(labeledIKM, suiteID...)
	labeledIKM = append(labeledIKM, label...)
	labeledIKM = append(labeledIKM, ikm...)
	return hkdf.Extract(sha256.New, labeledIKM, salt)
}

// labeledExpand implements LabeledExpand(prk, label, info, L) for HKDF-SHA256.
func labeledExpand(suiteID, prk []byte, label string, info []byte, length int) ([]byte, error) {
	if length < 0 || length > 0xffff {
		return nil, fmt.Errorf("hpke: invalid expand length %d", length)
	}
	labeledInfo := make([]byte, 0, 2+len(hpkeVersionLabel)+len(suiteID)+len(label)+len(info))
	labeledInfo = append(labeledInfo, i2osp2(uint16(length))...)
	labeledInfo = append(labeledInfo, hpkeVersionLabel...)
	labeledInfo = append(labeledInfo, suiteID...)
	labeledInfo = append(labeledInfo, label...)
	labeledInfo = append(labeledInfo, info...)
	return hkdf.Expand(sha256.New, prk, string(labeledInfo), length)
}

// newAEAD builds AES-GCM for a derived key of the suite's Nk length.
func newAEAD(key []byte) (cipher.AEAD, error) {
	if len(key) != 16 && len(key) != 24 && len(key) != 32 {
		return nil, errors.New("hpke: invalid AES key length")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// deriveKeyPairX25519 implements RFC 9180 DeriveKeyPair for
// DHKEM(X25519, HKDF-SHA256), used by the RFC test vector to reproduce the
// deterministic ephemeral and recipient keys.
func deriveKeyPairX25519(ikm []byte) (*ecdh.PrivateKey, []byte, error) {
	dkpPRK, err := labeledExtract(kemSuiteID, nil, "dkp_prk", ikm)
	if err != nil {
		return nil, nil, err
	}
	sk, err := labeledExpand(kemSuiteID, dkpPRK, "sk", nil, hpkeNpk)
	if err != nil {
		return nil, nil, err
	}
	priv, err := ecdh.X25519().NewPrivateKey(sk)
	if err != nil {
		return nil, nil, err
	}
	return priv, priv.PublicKey().Bytes(), nil
}

// i2osp2 encodes a 16-bit integer big-endian.
func i2osp2(v uint16) []byte {
	var out [2]byte
	binary.BigEndian.PutUint16(out[:], v)
	return out[:]
}

// concat joins byte slices.
func concat(parts ...[]byte) []byte {
	total := 0
	for _, part := range parts {
		total += len(part)
	}
	out := make([]byte, 0, total)
	for _, part := range parts {
		out = append(out, part...)
	}
	return out
}
