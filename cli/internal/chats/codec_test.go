package chats

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"testing"
)

// transcriptField encodes one field using a separate test-local encoder so the
// production transcript type is not compared with itself.
func transcriptField(raw []byte) []byte {
	out := make([]byte, 4+len(raw))
	binary.BigEndian.PutUint32(out[:4], uint32(len(raw)))
	copy(out[4:], raw)
	return out
}

func joinFields(fields ...[]byte) []byte {
	var out []byte
	for _, field := range fields {
		out = append(out, transcriptField(field)...)
	}
	return out
}

func TestKeyTranscriptGolden(t *testing.T) {
	hpkePub := bytes.Repeat([]byte{0x11}, 32)
	sigPub := bytes.Repeat([]byte{0x22}, 32)
	got := KeyTranscript("room-a", "user-1", "c2lkLXRlc3QtMTYtYnl0ZQ", hpkePub, sigPub)

	want := joinFields(
		[]byte("coon-chat/1 key"),
		[]byte("room-a"),
		[]byte("user-1"),
		[]byte("c2lkLXRlc3QtMTYtYnl0ZQ"),
		hpkePub,
		sigPub,
	)
	if !bytes.Equal(got, want) {
		t.Fatalf("KeyTranscript mismatch:\n got %x\nwant %x", got, want)
	}
	// First field is the 15-byte domain label with its 4-byte length.
	if !bytes.HasPrefix(got, []byte{0, 0, 0, 15}) {
		t.Errorf("domain length prefix = %x", got[:4])
	}
}

func TestKeyTranscriptPinnedHex(t *testing.T) {
	// Pinned golden bytes for a minimal transcript. Changing the encoding must
	// fail this test in tandem with the TypeScript server golden vector.
	got := KeyTranscript("r", "u", "s", []byte{1, 0xaa}, []byte{2, 0xbb})
	wantHex := "0000000f" + "636f6f6e2d636861742f31206b6579" +
		"0000000172" + "0000000175" + "0000000173" +
		"0000000201aa" + "0000000202bb"
	if gotHex := hex.EncodeToString(got); gotHex != wantHex {
		t.Errorf("KeyTranscript hex = %s, want %s", gotHex, wantHex)
	}
}

func TestMsgSignatureTranscriptGolden(t *testing.T) {
	recipients := []TranscriptRecipient{
		{UserID: "user-a", Ciphertext: []byte{0xde, 0xad}},
		{UserID: "user-b", Ciphertext: []byte{0xbe, 0xef, 0x00}},
	}
	got := MsgSignatureTranscript("room-a", "sender", "msg-id", "sid-id", 17, 1798000000000, 3412, recipients)

	want := joinFields(
		[]byte("coon-chat/1 msgsig"),
		[]byte("room-a"),
		[]byte("sender"),
		[]byte("msg-id"),
		[]byte("sid-id"),
		[]byte("17"),
		[]byte("1798000000000"),
		[]byte("3412"),
		[]byte("2"),
		[]byte("user-a"),
		[]byte{0xde, 0xad},
		[]byte("user-b"),
		[]byte{0xbe, 0xef, 0x00},
	)
	if !bytes.Equal(got, want) {
		t.Fatalf("MsgSignatureTranscript mismatch:\n got %x\nwant %x", got, want)
	}
}

func TestMsgSignatureTranscriptZeroRecipients(t *testing.T) {
	got := MsgSignatureTranscript("r", "u", "m", "s", 0, 0, 0, nil)
	want := joinFields(
		[]byte("coon-chat/1 msgsig"),
		[]byte("r"), []byte("u"), []byte("m"), []byte("s"),
		[]byte("0"), []byte("0"), []byte("0"), []byte("0"),
	)
	if !bytes.Equal(got, want) {
		t.Fatalf("zero-recipient transcript mismatch:\n got %x\nwant %x", got, want)
	}
}

func TestHPKEInfoAndAADGolden(t *testing.T) {
	recipientKey := []byte{0x33, 0x44}

	gotInfo := HPKEInfo("room-a", "msg-id", "alice", "sid-a", "bob", recipientKey)
	wantInfo := joinFields(
		[]byte("coon-chat/1 hpke info"),
		[]byte("room-a"),
		[]byte("msg-id"),
		[]byte("alice"),
		[]byte("sid-a"),
		[]byte("bob"),
		recipientKey,
	)
	if !bytes.Equal(gotInfo, wantInfo) {
		t.Fatalf("HPKEInfo mismatch:\n got %x\nwant %x", gotInfo, wantInfo)
	}

	gotAAD := HPKEAAD("room-a", "msg-id", "alice", "sid-a", "bob", 42)
	wantAAD := joinFields(
		[]byte("coon-chat/1 hpke aad"),
		[]byte("room-a"),
		[]byte("msg-id"),
		[]byte("alice"),
		[]byte("sid-a"),
		[]byte("bob"),
		[]byte("42"),
	)
	if !bytes.Equal(gotAAD, wantAAD) {
		t.Fatalf("HPKEAAD mismatch:\n got %x\nwant %x", gotAAD, wantAAD)
	}
}

func TestBase64URLStrict(t *testing.T) {
	raw := []byte{0xfb, 0xff, 0x00, 0x01}
	encoded := encodeBase64URL(raw)
	if encoded != "-_8AAQ" {
		t.Fatalf("encode = %q, want -_8AAQ", encoded)
	}
	decoded, err := decodeBase64URLExact(encoded, len(raw))
	if err != nil {
		t.Fatalf("decode exact: %v", err)
	}
	if !bytes.Equal(decoded, raw) {
		t.Errorf("decoded = %x, want %x", decoded, raw)
	}

	bad := []struct {
		name string
		in   string
		len  int
	}{
		{name: "padding", in: "-_8AAQ==", len: 4},
		{name: "standard alphabet", in: "+/8AAQ", len: 4},
		{name: "wrong length", in: "AAAA", len: 4},
		{name: "empty", in: "", len: 4},
		{name: "non-canonical trailing bits", in: "AB", len: 1},
		{name: "whitespace", in: "-_8A AQ", len: 4},
	}
	for _, tt := range bad {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := decodeBase64URLExact(tt.in, tt.len); err == nil {
				t.Errorf("decodeBase64URLExact(%q, %d) succeeded, want error", tt.in, tt.len)
			}
		})
	}

	// Range decoding enforces decoded bounds.
	if _, err := decodeBase64URLRange(encoded, 5, 8); err == nil {
		t.Error("range accepted ciphertext shorter than min")
	}
	if _, err := decodeBase64URLRange(encoded, 1, 3); err == nil {
		t.Error("range accepted ciphertext longer than max")
	}
	if got, err := decodeBase64URLRange(encoded, 4, 4); err != nil || !bytes.Equal(got, raw) {
		t.Errorf("range valid decode = %x, %v", got, err)
	}
}
