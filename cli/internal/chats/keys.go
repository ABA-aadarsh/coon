package chats

import (
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
)

// Sizes fixed by the wire contract.
const (
	// SIDBytes is the raw length of a membership session id.
	SIDBytes = 16
	// MsgIDBytes is the raw length of a message id.
	MsgIDBytes = 16
	// KeyBytes is the raw length of an X25519 or Ed25519 public key.
	KeyBytes = 32
	// SigBytes is the raw length of an Ed25519 signature.
	SigBytes = 64
)

// Identity is the ephemeral key set a client holds in memory for one room
// membership session. Nothing here is ever persisted or sent except the public
// values and signatures over them.
type Identity struct {
	// HPKEPriv is the X25519 private key used to open incoming HPKE messages.
	HPKEPriv *ecdh.PrivateKey
	// HPKEPub is the raw 32-byte X25519 public key.
	HPKEPub []byte
	// SigPriv is the Ed25519 signing key used for announcements and messages.
	SigPriv ed25519.PrivateKey
	// SigPub is the raw 32-byte Ed25519 public key.
	SigPub []byte
	// SIDBytesRaw is the raw 16-byte membership session id.
	SIDBytesRaw []byte
	// SIDString is the base64url (22 char) form of SIDBytesRaw.
	SIDString string
}

// GenerateIdentity creates a fresh X25519 + Ed25519 key pair and random sid
// from r. A nil reader uses crypto/rand.
func GenerateIdentity(r io.Reader) (*Identity, error) {
	if r == nil {
		r = rand.Reader
	}
	priv, err := ecdh.X25519().GenerateKey(r)
	if err != nil {
		return nil, err
	}
	sigPub, sigPriv, err := ed25519.GenerateKey(r)
	if err != nil {
		return nil, err
	}
	sid := make([]byte, SIDBytes)
	if _, err := io.ReadFull(r, sid); err != nil {
		return nil, err
	}
	return newIdentity(priv, sigPub, sigPriv, sid), nil
}

// newIdentity builds an Identity from already generated key material.
func newIdentity(priv *ecdh.PrivateKey, sigPub []byte, sigPriv ed25519.PrivateKey, sid []byte) *Identity {
	return &Identity{
		HPKEPriv:    priv,
		HPKEPub:     priv.PublicKey().Bytes(),
		SigPriv:     sigPriv,
		SigPub:      append([]byte(nil), sigPub...),
		SIDBytesRaw: append([]byte(nil), sid...),
		SIDString:   encodeBase64URL(sid),
	}
}

// signKeyAnnouncement signs the key announcement transcript. roomID and userID
// are bound to the server-attached identity, so a peer cannot announce keys for
// someone else.
func (id *Identity) signKeyAnnouncement(roomID, userID string) []byte {
	return ed25519.Sign(id.SigPriv, KeyTranscript(roomID, userID, id.SIDString, id.HPKEPub, id.SigPub))
}

// signMessage signs a canonical message signature transcript.
func (id *Identity) signMessage(transcript []byte) []byte {
	return ed25519.Sign(id.SigPriv, transcript)
}

// verifyKeyAnnouncement reports whether sig is a valid Ed25519 signature by
// sigPub over the announcement transcript. Sizes are checked strictly.
func verifyKeyAnnouncement(roomID, userID, sid string, hpkePub, sigPub, sig []byte) bool {
	if len(sigPub) != KeyBytes || len(sig) != SigBytes || len(hpkePub) != KeyBytes {
		return false
	}
	return ed25519.Verify(ed25519.PublicKey(sigPub), KeyTranscript(roomID, userID, sid, hpkePub, sigPub), sig)
}

// newMessageID draws a random 16-byte message id from r and returns its
// base64url form and raw bytes.
func newMessageID(r io.Reader) (string, error) {
	raw := make([]byte, MsgIDBytes)
	if _, err := io.ReadFull(r, raw); err != nil {
		return "", err
	}
	return encodeBase64URL(raw), nil
}

// validateIdentity checks an externally supplied Identity (tests) has the
// shapes the protocol expects.
func validateIdentity(id *Identity) error {
	if id == nil || id.HPKEPriv == nil || id.SigPriv == nil {
		return errors.New("invalid identity")
	}
	if len(id.HPKEPub) != KeyBytes || len(id.SigPub) != KeyBytes || len(id.SigPriv) != ed25519.PrivateKeySize {
		return errors.New("invalid identity key sizes")
	}
	if len(id.SIDBytesRaw) != SIDBytes || len(id.SIDString) != 22 {
		return errors.New("invalid identity sid")
	}
	return nil
}
