package chats

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"unicode/utf8"
)

// Protocol limits and close codes from the wire contract.
const (
	// ProtocolVersion is the only frame version this client speaks.
	ProtocolVersion = 1
	// MaxFrameBytes caps every application frame before parsing.
	MaxFrameBytes = 131072
	// MaxPlaintextBytes caps a message plaintext in UTF-8 bytes.
	MaxPlaintextBytes = 8192
	// MaxRecipients caps the recipient array in one message.
	MaxRecipients = 7
	// MaxMembers caps a room including the creator.
	MaxMembers = 8
	// MinCiphertextBytes is HPKE enc(32) plus the AES-GCM tag(16).
	MinCiphertextBytes = 48
	// MaxCiphertextBytes is the plaintext cap plus enc and tag.
	MaxCiphertextBytes = MaxPlaintextBytes + 48
	// maxSafeInteger is the largest integer a JavaScript client represents
	// exactly; the contract restricts n and ts to this range.
	maxSafeInteger = 1<<53 - 1

	// WebSocket close codes sent by the server.
	CloseRoomClosed         = 4001
	CloseReplaced           = 4002
	CloseUnsupportedVersion = 4003
	CloseRemoved            = 4004
	CloseBadFrameOrRate     = 4008
)

var (
	errBadFrame           = errors.New("invalid frame")
	errUnsupportedVersion = errors.New("unsupported protocol version")
	errFrameTooLarge      = errors.New("frame too large")
)

// Server frame error codes fixed by the contract.
var errorCodes = map[string]bool{
	"BAD_FRAME":             true,
	"UNSUPPORTED_VERSION":   true,
	"NOT_A_MEMBER":          true,
	"RECIPIENT_UNAVAILABLE": true,
	"RATE_LIMITED":          true,
	"TOO_LARGE":             true,
	"ROOM_CLOSED":           true,
	"INTERNAL_ERROR":        true,
}

// keyAnnouncement is the wire shape of a public-key announcement.
type keyAnnouncement struct {
	Sid     string `json:"sid"`
	HPKEPub string `json:"hpkePub"`
	SigPub  string `json:"sigPub"`
	Sig     string `json:"sig"`
}

// decodedKey is a structurally valid, strict-decoded key announcement.
type decodedKey struct {
	sid     string
	hpkePub []byte
	sigPub  []byte
	sig     []byte
}

// decode validates shapes and canonical base64url lengths.
func (k keyAnnouncement) decode() (decodedKey, error) {
	if _, err := decodeBase64URLExact(k.Sid, SIDBytes); err != nil {
		return decodedKey{}, errBadFrame
	}
	hpkePub, err := decodeBase64URLExact(k.HPKEPub, KeyBytes)
	if err != nil {
		return decodedKey{}, errBadFrame
	}
	sigPub, err := decodeBase64URLExact(k.SigPub, KeyBytes)
	if err != nil {
		return decodedKey{}, errBadFrame
	}
	sig, err := decodeBase64URLExact(k.Sig, SigBytes)
	if err != nil {
		return decodedKey{}, errBadFrame
	}
	return decodedKey{sid: k.Sid, hpkePub: hpkePub, sigPub: sigPub, sig: sig}, nil
}

// memberInfo is the wire shape of a presence member (hello.you, members,
// presence.join.member).
type memberInfo struct {
	UserID string `json:"userId"`
	Name   string `json:"name"`
	Role   string `json:"role"`
	ConnID string `json:"connId"`
}

// helloMember is one entry of hello.members.
type helloMember struct {
	UserID string           `json:"userId"`
	Name   string           `json:"name"`
	Role   string           `json:"role"`
	ConnID string           `json:"connId"`
	Key    *keyAnnouncement `json:"key,omitempty"`
}

type helloFrame struct {
	V                 int           `json:"v"`
	Type              string        `json:"type"`
	RoomID            string        `json:"roomId"`
	ExpiresAt         int64         `json:"expiresAt"`
	You               memberInfo    `json:"you"`
	Members           []helloMember `json:"members"`
	MaxPlaintextBytes int           `json:"maxPlaintextBytes"`
	MaxMembers        int           `json:"maxMembers"`
}

type presenceJoinFrame struct {
	V      int        `json:"v"`
	Type   string     `json:"type"`
	Member memberInfo `json:"member"`
}

type presenceKeyFrame struct {
	V      int             `json:"v"`
	Type   string          `json:"type"`
	UserID string          `json:"userId"`
	ConnID string          `json:"connId"`
	Key    keyAnnouncement `json:"key"`
}

type presenceLeaveFrame struct {
	V      int    `json:"v"`
	Type   string `json:"type"`
	UserID string `json:"userId"`
	ConnID string `json:"connId"`
	Reason string `json:"reason"`
}

// wireRecipient is one recipient entry on both client and server msg frames.
type wireRecipient struct {
	UserID string `json:"userId"`
	Ct     string `json:"ct"`
}

type serverMsgFrame struct {
	V              int             `json:"v"`
	Type           string          `json:"type"`
	From           string          `json:"from"`
	FromConnID     string          `json:"fromConnId"`
	MsgID          string          `json:"msgId"`
	Sid            string          `json:"sid"`
	N              int64           `json:"n"`
	Ts             int64           `json:"ts"`
	PlaintextBytes int64           `json:"plaintextBytes"`
	To             []wireRecipient `json:"to"`
	Sig            string          `json:"sig"`
	At             int64           `json:"at"`
}

type ackFrame struct {
	V     int    `json:"v"`
	Type  string `json:"type"`
	MsgID string `json:"msgId"`
	At    int64  `json:"at"`
}

type roomClosedFrame struct {
	V      int    `json:"v"`
	Type   string `json:"type"`
	Reason string `json:"reason"`
}

type errorFrame struct {
	V       int     `json:"v"`
	Type    string  `json:"type"`
	Code    string  `json:"code"`
	Message string  `json:"message"`
	Ref     *string `json:"ref,omitempty"`
}

// decodedRecipient is a validated recipient with decoded ciphertext.
type decodedRecipient struct {
	userID string
	ct     []byte
}

// decodedMessage is a structurally valid server msg frame ready for signature
// and decryption checks.
type decodedMessage struct {
	from           string
	fromConnID     string
	msgID          string
	sid            string
	n              int64
	ts             int64
	plaintextBytes int64
	to             []decodedRecipient
	sig            []byte
	at             int64
	// recipients maps user ID to ciphertext for lookup by the recipient.
}

// serverFrame is the union returned by decodeServerFrame.
type serverFrame interface{ frameType() string }

func (f *helloFrame) frameType() string         { return "hello" }
func (f *presenceJoinFrame) frameType() string  { return "presence.join" }
func (f *presenceKeyFrame) frameType() string   { return "presence.key" }
func (f *presenceLeaveFrame) frameType() string { return "presence.leave" }
func (f *serverMsgFrame) frameType() string     { return "msg" }
func (f *ackFrame) frameType() string           { return "ack" }
func (f *roomClosedFrame) frameType() string    { return "room.closed" }
func (f *errorFrame) frameType() string         { return "error" }

// unmarshalStrict decodes exactly one JSON value into out, rejecting unknown
// keys and trailing data.
func unmarshalStrict(raw []byte, out any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return err
	}
	var trailing json.RawMessage
	if err := dec.Decode(&trailing); err != io.EOF {
		if err == nil {
			return errors.New("trailing data")
		}
		return err
	}
	return nil
}

// decodeServerFrame parses one server text frame strictly. Unknown keys, wrong
// versions, malformed base64url, wrong lengths and out-of-range numbers fail.
func decodeServerFrame(raw []byte) (serverFrame, error) {
	if len(raw) > MaxFrameBytes {
		return nil, errFrameTooLarge
	}
	if len(raw) == 0 || !utf8.Valid(raw) {
		return nil, errBadFrame
	}
	var header struct {
		V    *int   `json:"v"`
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &header); err != nil {
		return nil, errBadFrame
	}
	if header.V == nil || *header.V != ProtocolVersion {
		return nil, errUnsupportedVersion
	}
	if header.Type == "" {
		return nil, errBadFrame
	}

	switch header.Type {
	case "hello":
		var f helloFrame
		if err := unmarshalStrict(raw, &f); err != nil {
			return nil, errBadFrame
		}
		if err := validateHello(&f); err != nil {
			return nil, err
		}
		return &f, nil
	case "presence.join":
		var f presenceJoinFrame
		if err := unmarshalStrict(raw, &f); err != nil {
			return nil, errBadFrame
		}
		if err := validateMemberInfo(&f.Member); err != nil {
			return nil, err
		}
		return &f, nil
	case "presence.key":
		var f presenceKeyFrame
		if err := unmarshalStrict(raw, &f); err != nil {
			return nil, errBadFrame
		}
		if f.UserID == "" || f.ConnID == "" {
			return nil, errBadFrame
		}
		if _, err := f.Key.decode(); err != nil {
			return nil, err
		}
		return &f, nil
	case "presence.leave":
		var f presenceLeaveFrame
		if err := unmarshalStrict(raw, &f); err != nil {
			return nil, errBadFrame
		}
		if f.UserID == "" || f.ConnID == "" || !validLeaveReason(f.Reason) {
			return nil, errBadFrame
		}
		return &f, nil
	case "msg":
		var f serverMsgFrame
		if err := unmarshalStrict(raw, &f); err != nil {
			return nil, errBadFrame
		}
		if _, err := decodeMessage(&f); err != nil {
			return nil, err
		}
		return &f, nil
	case "ack":
		var f ackFrame
		if err := unmarshalStrict(raw, &f); err != nil {
			return nil, errBadFrame
		}
		if _, err := decodeBase64URLExact(f.MsgID, MsgIDBytes); err != nil {
			return nil, errBadFrame
		}
		if f.At < 0 || f.At > maxSafeInteger {
			return nil, errBadFrame
		}
		return &f, nil
	case "room.closed":
		var f roomClosedFrame
		if err := unmarshalStrict(raw, &f); err != nil {
			return nil, errBadFrame
		}
		if f.Reason != "closed" && f.Reason != "expired" {
			return nil, errBadFrame
		}
		return &f, nil
	case "error":
		var f errorFrame
		if err := unmarshalStrict(raw, &f); err != nil {
			return nil, errBadFrame
		}
		if !errorCodes[f.Code] || f.Message == "" || len(f.Message) > 256 {
			return nil, errBadFrame
		}
		if f.Ref != nil && len(*f.Ref) > 128 {
			return nil, errBadFrame
		}
		return &f, nil
	default:
		return nil, errBadFrame
	}
}

// validateHello checks hello fields and structural key shapes. Key
// self-signatures are verified when the state machine applies the frame so one
// bad member key does not make the whole presence snapshot unusable.
func validateHello(f *helloFrame) error {
	if f.RoomID == "" || f.ExpiresAt <= 0 {
		return errBadFrame
	}
	if err := validateMemberInfo(&f.You); err != nil {
		return err
	}
	if f.MaxPlaintextBytes <= 0 || f.MaxPlaintextBytes > MaxPlaintextBytes {
		return errBadFrame
	}
	if f.MaxMembers <= 0 || f.MaxMembers > MaxMembers {
		return errBadFrame
	}
	if len(f.Members) > f.MaxMembers {
		return errBadFrame
	}
	seenUser := make(map[string]bool, len(f.Members))
	seenConn := make(map[string]bool, len(f.Members))
	for i := range f.Members {
		m := &f.Members[i]
		if m.UserID == "" || m.ConnID == "" || m.Role == "" {
			return errBadFrame
		}
		if seenUser[m.UserID] || seenConn[m.ConnID] {
			return errBadFrame
		}
		seenUser[m.UserID] = true
		seenConn[m.ConnID] = true
		if m.Key != nil {
			if _, err := m.Key.decode(); err != nil {
				return err
			}
		}
	}
	return nil
}

// validateMemberInfo checks the identity fields shared by presence frames.
func validateMemberInfo(m *memberInfo) error {
	if m.UserID == "" || m.ConnID == "" || m.Role == "" {
		return errBadFrame
	}
	return nil
}

// validLeaveReason reports whether r is one of the fixed leave reasons.
func validLeaveReason(r string) bool {
	switch r {
	case "left", "replaced", "removed", "closed", "expired":
		return true
	default:
		return false
	}
}

// decodeMessage validates every server msg field and decodes recipient
// ciphertexts. It does not verify the signature or decrypt anything.
func decodeMessage(f *serverMsgFrame) (*decodedMessage, error) {
	if f.From == "" || f.FromConnID == "" {
		return nil, errBadFrame
	}
	if _, err := decodeBase64URLExact(f.MsgID, MsgIDBytes); err != nil {
		return nil, errBadFrame
	}
	if _, err := decodeBase64URLExact(f.Sid, SIDBytes); err != nil {
		return nil, errBadFrame
	}
	if f.N < 0 || f.N > maxSafeInteger {
		return nil, errBadFrame
	}
	if f.Ts < 0 || f.Ts > maxSafeInteger {
		return nil, errBadFrame
	}
	if f.PlaintextBytes < 0 || f.PlaintextBytes > MaxPlaintextBytes {
		return nil, errBadFrame
	}
	if f.At < 0 || f.At > maxSafeInteger {
		return nil, errBadFrame
	}
	if len(f.To) < 1 || len(f.To) > MaxRecipients {
		return nil, errBadFrame
	}
	sig, err := decodeBase64URLExact(f.Sig, SigBytes)
	if err != nil {
		return nil, errBadFrame
	}
	out := &decodedMessage{
		from:           f.From,
		fromConnID:     f.FromConnID,
		msgID:          f.MsgID,
		sid:            f.Sid,
		n:              f.N,
		ts:             f.Ts,
		plaintextBytes: f.PlaintextBytes,
		sig:            sig,
		at:             f.At,
		to:             make([]decodedRecipient, 0, len(f.To)),
	}
	for i, r := range f.To {
		if r.UserID == "" || r.UserID == f.From {
			return nil, errBadFrame
		}
		if i > 0 && r.UserID <= f.To[i-1].UserID {
			return nil, errBadFrame
		}
		ct, err := decodeBase64URLRange(r.Ct, MinCiphertextBytes, MaxCiphertextBytes)
		if err != nil {
			return nil, errBadFrame
		}
		out.to = append(out.to, decodedRecipient{userID: r.UserID, ct: ct})
	}
	return out, nil
}

// recipients returns the decoded recipient list in wire (ascending) order.
// The wire validation guarantees the ordering.
func (m *decodedMessage) recipients() []TranscriptRecipient {
	out := make([]TranscriptRecipient, 0, len(m.to))
	for _, r := range m.to {
		out = append(out, TranscriptRecipient{UserID: r.userID, Ciphertext: r.ct})
	}
	return out
}

// ciphertextFor returns the decoded ciphertext addressed to userID.
func (m *decodedMessage) ciphertextFor(userID string) ([]byte, bool) {
	for _, r := range m.to {
		if r.userID == userID {
			return r.ct, true
		}
	}
	return nil, false
}

// transcript returns the canonical message signature payload for this frame.
func (m *decodedMessage) transcript(roomID string) []byte {
	return MsgSignatureTranscript(roomID, m.from, m.msgID, m.sid, m.n, m.ts, int(m.plaintextBytes), m.recipients())
}

// Client -> server frame structs. Field order is fixed so json.Marshal output is
// deterministic.

type keyAnnounceClientFrame struct {
	V       int    `json:"v"`
	Type    string `json:"type"`
	Sid     string `json:"sid"`
	HPKEPub string `json:"hpkePub"`
	SigPub  string `json:"sigPub"`
	Sig     string `json:"sig"`
}

type msgClientFrame struct {
	V              int             `json:"v"`
	Type           string          `json:"type"`
	MsgID          string          `json:"msgId"`
	Sid            string          `json:"sid"`
	N              int64           `json:"n"`
	Ts             int64           `json:"ts"`
	PlaintextBytes int             `json:"plaintextBytes"`
	To             []wireRecipient `json:"to"`
	Sig            string          `json:"sig"`
}
