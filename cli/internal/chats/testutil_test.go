package chats

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"sort"
	"testing"
	"time"
)

// newTestIdentity generates a fresh ephemeral identity for tests.
func newTestIdentity(t *testing.T) *Identity {
	t.Helper()
	id, err := GenerateIdentity(rand.Reader)
	if err != nil {
		t.Fatalf("generate identity: %v", err)
	}
	return id
}

// makeKeyAnnouncement produces a valid key announcement for id bound to
// roomID and userID.
func makeKeyAnnouncement(t *testing.T, roomID, userID string, id *Identity) keyAnnouncement {
	t.Helper()
	sig := id.signKeyAnnouncement(roomID, userID)
	return keyAnnouncement{
		Sid:     id.SIDString,
		HPKEPub: encodeBase64URL(id.HPKEPub),
		SigPub:  encodeBase64URL(id.SigPub),
		Sig:     encodeBase64URL(sig),
	}
}

// fixedMsgID returns a canonical 22-char msgId whose 16 bytes are all b.
func fixedMsgID(b byte) string {
	return encodeBase64URL(bytes.Repeat([]byte{b}, MsgIDBytes))
}

// testRecipient is one encryption target for a test message frame.
type testRecipient struct {
	userID  string
	hpkePub []byte
}

// buildServerMsg builds a validly signed server msg frame from sender to the
// given recipients. Recipients are sorted ascending by userID before use so
// the emitted `to` array is valid.
func buildServerMsg(t *testing.T, roomID, senderUserID, senderConnID string, sender *Identity, recipients []testRecipient, n, ts int64, msgID string, plaintext []byte) serverMsgFrame {
	t.Helper()
	sorted := append([]testRecipient(nil), recipients...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].userID < sorted[j].userID })

	to := make([]wireRecipient, 0, len(sorted))
	transcriptRecipients := make([]TranscriptRecipient, 0, len(sorted))
	for _, r := range sorted {
		info := HPKEInfo(roomID, msgID, senderUserID, sender.SIDString, r.userID, r.hpkePub)
		aad := HPKEAAD(roomID, msgID, senderUserID, sender.SIDString, r.userID, n)
		sealed, err := SealBase(r.hpkePub, info, aad, plaintext)
		if err != nil {
			t.Fatalf("seal test message: %v", err)
		}
		to = append(to, wireRecipient{UserID: r.userID, Ct: encodeBase64URL(sealed)})
		transcriptRecipients = append(transcriptRecipients, TranscriptRecipient{UserID: r.userID, Ciphertext: sealed})
	}
	transcript := MsgSignatureTranscript(roomID, senderUserID, msgID, sender.SIDString, n, ts, len(plaintext), transcriptRecipients)
	sig := sender.signMessage(transcript)
	return serverMsgFrame{
		V:              ProtocolVersion,
		Type:           "msg",
		From:           senderUserID,
		FromConnID:     senderConnID,
		MsgID:          msgID,
		Sid:            sender.SIDString,
		N:              n,
		Ts:             ts,
		PlaintextBytes: int64(len(plaintext)),
		To:             to,
		Sig:            encodeBase64URL(sig),
		At:             time.Now().UnixMilli(),
	}
}

// buildHelloRaw builds a hello frame with the given you and members and
// marshals it. expiresAt defaults to an hour from now when zero.
func buildHelloRaw(t *testing.T, roomID string, you helloMember, members []helloMember) []byte {
	t.Helper()
	expires := time.Now().Add(time.Hour).UnixMilli()
	raw, err := json.Marshal(helloFrame{
		V:         ProtocolVersion,
		Type:      "hello",
		RoomID:    roomID,
		ExpiresAt: expires,
		You: memberInfo{
			UserID: you.UserID, Name: you.Name, Role: you.Role, ConnID: you.ConnID,
		},
		Members:           members,
		MaxPlaintextBytes: MaxPlaintextBytes,
		MaxMembers:        MaxMembers,
	})
	if err != nil {
		t.Fatalf("marshal hello: %v", err)
	}
	return raw
}

// marshalJSON marshals v or fails the test.
func marshalJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal frame: %v", err)
	}
	return raw
}
