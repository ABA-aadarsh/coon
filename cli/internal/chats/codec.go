// Package chats implements the coon ephemeral chat client protocol:
// canonical transcript encoding, HPKE Base mode, Ed25519 signatures and the
// WebSocket state machine (plans/sprint-2/04-implementation-contract.md,
// plans/sprint-2/03-ephemeral-chat-design.md sections 4.3-4.8, 6, 7.6-7.7).
package chats

import (
	"encoding/base64"
	"encoding/binary"
	"errors"
	"strconv"
)

// Domain separation labels from the wire contract. Every signed or encrypted
// transcript starts with one of these exact UTF-8 strings.
const (
	domainKey      = "coon-chat/1 key"
	domainMsgSig   = "coon-chat/1 msgsig"
	domainHPKEInfo = "coon-chat/1 hpke info"
	domainHPKEAAD  = "coon-chat/1 hpke aad"
)

// transcript builds the canonical byte-exact encoding shared with the server:
// every field is a 4-byte big-endian unsigned length followed by that many
// bytes, and numbers are encoded as their decimal ASCII string.
type transcript struct {
	buf []byte
}

// addBytes appends one length-prefixed field.
func (t *transcript) addBytes(b []byte) {
	var size [4]byte
	binary.BigEndian.PutUint32(size[:], uint32(len(b)))
	t.buf = append(t.buf, size[:]...)
	t.buf = append(t.buf, b...)
}

// addString appends one length-prefixed UTF-8 string field.
func (t *transcript) addString(s string) {
	t.addBytes([]byte(s))
}

// addInt appends one decimal-encoded, length-prefixed number field.
func (t *transcript) addInt(v int64) {
	t.addString(strconv.FormatInt(v, 10))
}

// bytes returns the encoded transcript.
func (t *transcript) bytes() []byte { return t.buf }

// TranscriptRecipient is one recipient entry in a message signature transcript.
type TranscriptRecipient struct {
	UserID     string
	Ciphertext []byte
}

// KeyTranscript encodes the `coon-chat/1 key` signature payload in field order:
// room ID, user ID, sid (base64url string), raw HPKE public key, raw Ed25519
// public key.
func KeyTranscript(roomID, userID, sid string, hpkePub, sigPub []byte) []byte {
	t := &transcript{}
	t.addString(domainKey)
	t.addString(roomID)
	t.addString(userID)
	t.addString(sid)
	t.addBytes(hpkePub)
	t.addBytes(sigPub)
	return t.bytes()
}

// MsgSignatureTranscript encodes the `coon-chat/1 msgsig` payload in field order:
// room ID, sender user ID, msgId (string), sid (string), n, ts, plaintextBytes,
// recipient count, then each recipient sorted ascending by user ID with its raw
// ciphertext bytes. Callers pass recipients already sorted; this function does
// not reorder them so a caller bug cannot silently change a signature.
func MsgSignatureTranscript(roomID, fromUserID, msgID, sid string, n, ts int64, plaintextBytes int, recipients []TranscriptRecipient) []byte {
	t := &transcript{}
	t.addString(domainMsgSig)
	t.addString(roomID)
	t.addString(fromUserID)
	t.addString(msgID)
	t.addString(sid)
	t.addInt(n)
	t.addInt(ts)
	t.addInt(int64(plaintextBytes))
	t.addInt(int64(len(recipients)))
	for _, r := range recipients {
		t.addString(r.UserID)
		t.addBytes(r.Ciphertext)
	}
	return t.bytes()
}

// HPKEInfo encodes the per-recipient HPKE `info` value: domain label, room ID,
// message ID, sender user ID, sender sid, recipient user ID, recipient raw
// HPKE public key.
func HPKEInfo(roomID, msgID, fromUserID, sid, toUserID string, recipientHPKEPub []byte) []byte {
	t := &transcript{}
	t.addString(domainHPKEInfo)
	t.addString(roomID)
	t.addString(msgID)
	t.addString(fromUserID)
	t.addString(sid)
	t.addString(toUserID)
	t.addBytes(recipientHPKEPub)
	return t.bytes()
}

// HPKEAAD encodes the per-recipient HPKE associated data: domain label, room
// ID, message ID, sender user ID, sender sid, recipient user ID, sequence n.
func HPKEAAD(roomID, msgID, fromUserID, sid, toUserID string, n int64) []byte {
	t := &transcript{}
	t.addString(domainHPKEAAD)
	t.addString(roomID)
	t.addString(msgID)
	t.addString(fromUserID)
	t.addString(sid)
	t.addString(toUserID)
	t.addInt(n)
	return t.bytes()
}

// base64url is the unpadded URL-safe alphabet shared by every wire field.
var base64url = base64.RawURLEncoding.Strict()

// encodeBase64URL encodes raw bytes as unpadded base64url.
func encodeBase64URL(raw []byte) string {
	return base64.RawURLEncoding.EncodeToString(raw)
}

// decodeBase64URLExact strictly decodes an unpadded base64url string whose
// decoded length must equal wantLen. Padding, non-canonical trailing bits and
// wrong lengths are rejected.
func decodeBase64URLExact(s string, wantLen int) ([]byte, error) {
	if wantLen < 0 || len(s) != base64.RawURLEncoding.EncodedLen(wantLen) {
		return nil, errors.New("invalid base64url length")
	}
	return decodeBase64URLCanonical(s, wantLen, wantLen)
}

// decodeBase64URLRange strictly decodes an unpadded base64url string whose
// decoded length is in [minLen, maxLen].
func decodeBase64URLRange(s string, minLen, maxLen int) ([]byte, error) {
	if maxLen < minLen || minLen < 0 {
		return nil, errors.New("invalid base64url bounds")
	}
	// Reject encodings that cannot possibly fit before allocating.
	if len(s) > base64.RawURLEncoding.EncodedLen(maxLen) {
		return nil, errors.New("invalid base64url length")
	}
	return decodeBase64URLCanonical(s, minLen, maxLen)
}

// decodeBase64URLCanonical decodes and re-encodes to prove the input is the
// unique canonical encoding of its bytes.
func decodeBase64URLCanonical(s string, minLen, maxLen int) ([]byte, error) {
	if s == "" {
		return nil, errors.New("empty base64url")
	}
	raw, err := base64url.DecodeString(s)
	if err != nil {
		return nil, err
	}
	if len(raw) < minLen || len(raw) > maxLen {
		return nil, errors.New("invalid base64url decoded length")
	}
	if encodeBase64URL(raw) != s {
		return nil, errors.New("non-canonical base64url")
	}
	return raw, nil
}
