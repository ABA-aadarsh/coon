package chats

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// TestEndToEndAliceToBobNoPlaintextOnRelay runs two real protocol clients
// against an in-memory fake relay: Alice and Bob exchange messages, both sides
// decrypt, and the relay's recorded frames contain no plaintext, no private
// keys and only opaque HPKE ciphertexts.
func TestEndToEndAliceToBobNoPlaintextOnRelay(t *testing.T) {
	const roomID = "room-e2e"
	relay := newTestRelay(t, roomID, relayAlice, relayBob)

	alice, aliceLog, aliceCancel, aliceDone := startTestClient(t, Config{
		BaseURL: relay.URL(), Token: relayAlice.token, RoomID: roomID,
	})
	waitConnected(t, aliceLog)

	bob, bobLog, bobCancel, bobDone := startTestClient(t, Config{
		BaseURL: relay.URL(), Token: relayBob.token, RoomID: roomID,
	})
	waitConnected(t, bobLog)

	// Alice sees Bob join and announce keys; Bob received Alice's key in hello.
	aliceLog.waitFor(t, "bob presence.key", func(events []Event) bool {
		for _, e := range events {
			if e.Kind == EventPresenceKey && e.Name == "Bob" {
				return true
			}
		}
		return false
	})
	waitForClientKey(t, bob, "user-alice")

	// Alice -> Bob.
	const secret = "super-secret-credential-42"
	if err := alice.Send(secret); err != nil {
		t.Fatalf("Alice.Send: %v", err)
	}
	aliceLog.waitFor(t, "alice sent echo", func(events []Event) bool {
		for _, e := range events {
			if e.Kind == EventSent && e.Name == "Alice" && e.Text == secret {
				return true
			}
		}
		return false
	})
	got := waitMessage(t, bobLog, secret)
	if got.Name != "Alice" || got.UserID != relayAlice.userID {
		t.Errorf("Bob message event = %+v", got)
	}
	aliceLog.waitFor(t, "alice ack", func(events []Event) bool {
		return hasEventKind(events, EventAck)
	})

	// Second message proves n increments per (sender, sid).
	const second = "second-credential-line"
	if err := alice.Send(second); err != nil {
		t.Fatalf("Alice second Send: %v", err)
	}
	waitMessage(t, bobLog, second)

	// Bob -> Alice reply.
	const reply = "reply-from-bob-cert"
	if err := bob.Send(reply); err != nil {
		t.Fatalf("Bob.Send: %v", err)
	}
	replyEvent := waitMessage(t, aliceLog, reply)
	if replyEvent.Name != "Bob" {
		t.Errorf("Alice reply event name = %q, want Bob", replyEvent.Name)
	}
	bobLog.waitFor(t, "bob reply echo", func(events []Event) bool {
		for _, e := range events {
			if e.Kind == EventSent && e.Name == "Bob" && e.Text == reply {
				return true
			}
		}
		return false
	})

	// The relay (server side) recorded every frame. Assert none contains
	// plaintext or private key material, and that msg frames carry ciphertexts.
	frames := relay.recentFrames()
	if len(frames) == 0 {
		t.Fatal("relay recorded no frames")
	}
	secrets := [][]byte{
		[]byte(secret), []byte(second), []byte(reply),
		alice.identity.HPKEPriv.Bytes(), alice.identity.SigPriv,
		bob.identity.HPKEPriv.Bytes(), bob.identity.SigPriv,
	}
	for i, raw := range frames {
		for _, forbidden := range secrets {
			if bytes.Contains(raw, forbidden) {
				t.Fatalf("relay frame %d leaked plaintext or a private key", i)
			}
		}
	}

	type parsedMsg struct {
		sid     string
		n       int64
		msgID   string
		to      []wireRecipient
		payload string
	}
	var aliceMsgs []parsedMsg
	var bobMsgs []parsedMsg
	for _, raw := range frames {
		var header struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(raw, &header); err != nil {
			t.Fatalf("relay frame is not JSON: %v", err)
		}
		if header.Type != "msg" {
			continue
		}
		var frame msgClientFrame
		if err := json.Unmarshal(raw, &frame); err != nil {
			t.Fatalf("relay msg frame decode: %v", err)
		}
		if len(frame.To) != 1 {
			t.Fatalf("msg recipients = %d, want 1", len(frame.To))
		}
		ct, err := decodeBase64URLRange(frame.To[0].Ct, MinCiphertextBytes, MaxCiphertextBytes)
		if err != nil {
			t.Fatalf("ct not canonical base64url: %v", err)
		}
		if wantLen := hpkeNenc + frame.PlaintextBytes + hpkeNt; len(ct) != wantLen {
			t.Errorf("ct length = %d, want %d", len(ct), wantLen)
		}
		pm := parsedMsg{sid: frame.Sid, n: frame.N, msgID: frame.MsgID, to: frame.To}
		switch frame.Sid {
		case alice.identity.SIDString:
			aliceMsgs = append(aliceMsgs, pm)
		case bob.identity.SIDString:
			bobMsgs = append(bobMsgs, pm)
		default:
			t.Errorf("unknown sender sid %q", frame.Sid)
		}
	}
	if len(aliceMsgs) != 2 || len(bobMsgs) != 1 {
		t.Fatalf("relay msg counts alice=%d bob=%d, want 2 and 1", len(aliceMsgs), len(bobMsgs))
	}
	if aliceMsgs[0].n != 0 || aliceMsgs[1].n != 1 {
		t.Errorf("Alice n sequence = %d,%d, want 0,1", aliceMsgs[0].n, aliceMsgs[1].n)
	}
	if aliceMsgs[0].msgID == aliceMsgs[1].msgID {
		t.Error("Alice reused a msgId")
	}
	if bobMsgs[0].n != 0 {
		t.Errorf("Bob first n = %d, want 0", bobMsgs[0].n)
	}
	for _, pm := range append(append([]parsedMsg{}, aliceMsgs...), bobMsgs...) {
		for _, forbidden := range []string{secret, second, reply} {
			if strings.Contains(pm.to[0].Ct, forbidden) {
				t.Errorf("ciphertext contains plaintext %q", forbidden)
			}
		}
	}

	aliceCancel()
	if err := waitDone(t, aliceDone); err != nil {
		t.Errorf("Alice Run error = %v", err)
	}
	bobCancel()
	if err := waitDone(t, bobDone); err != nil {
		t.Errorf("Bob Run error = %v", err)
	}
}

// TestEndToEndPresenceLeaveAfterDisconnect checks that the remaining client
// learns about the departure and stops encrypting to the gone member.
func TestEndToEndPresenceLeaveAfterDisconnect(t *testing.T) {
	const roomID = "room-e2e-2"
	relay := newTestRelay(t, roomID, relayAlice, relayBob)
	alice, aliceLog, aliceCancel, aliceDone := startTestClient(t, Config{
		BaseURL: relay.URL(), Token: relayAlice.token, RoomID: roomID,
	})
	waitConnected(t, aliceLog)
	_, bobLog, bobCancel, bobDone := startTestClient(t, Config{
		BaseURL: relay.URL(), Token: relayBob.token, RoomID: roomID,
	})
	waitConnected(t, bobLog)
	aliceLog.waitFor(t, "bob keyed", func(events []Event) bool {
		for _, e := range events {
			if e.Kind == EventPresenceKey && e.Name == "Bob" {
				return true
			}
		}
		return false
	})

	bobCancel()
	if err := waitDone(t, bobDone); err != nil {
		t.Errorf("Bob Run error = %v", err)
	}
	aliceLog.waitFor(t, "bob leave", func(events []Event) bool {
		for _, e := range events {
			if e.Kind == EventPresenceLeave && e.Name == "Bob" && e.Reason == "left" {
				return true
			}
		}
		return false
	})
	if err := alice.Send("nobody"); !errors.Is(err, ErrNoRecipients) {
		t.Errorf("Alice.Send after Bob left = %v, want ErrNoRecipients", err)
	}
	aliceCancel()
	if err := waitDone(t, aliceDone); err != nil {
		t.Errorf("Alice Run error = %v", err)
	}
}
