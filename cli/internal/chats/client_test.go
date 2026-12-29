package chats

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// newWSHandlerServer starts an httptest WebSocket server running handler for
// each upgraded connection. It validates nothing about auth so scripts can
// inspect the request themselves.
func newWSHandlerServer(t *testing.T, handler func(conn *websocket.Conn, req *http.Request)) *httptest.Server {
	t.Helper()
	upgrader := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		handler(conn, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// feeder sends a hello, waits for the client's key.announce, then writes raw
// frames supplied by the test.
type feeder struct {
	srv        *httptest.Server
	sendCh     chan []byte
	doneCh     chan struct{}
	doneOnce   sync.Once
	mu         sync.Mutex
	authHeader string
	announce   []byte
}

func newFeeder(t *testing.T, hello []byte) *feeder {
	t.Helper()
	f := &feeder{
		sendCh: make(chan []byte, 32),
		doneCh: make(chan struct{}),
	}
	upgrader := websocket.Upgrader{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.authHeader = r.Header.Get("Authorization")
		f.mu.Unlock()
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		if err := conn.WriteMessage(websocket.TextMessage, hello); err != nil {
			return
		}
		_, data, err := conn.ReadMessage()
		if err != nil {
			return
		}
		f.mu.Lock()
		f.announce = append([]byte(nil), data...)
		f.mu.Unlock()
		for {
			select {
			case raw := <-f.sendCh:
				if err := conn.WriteMessage(websocket.TextMessage, raw); err != nil {
					return
				}
			case <-f.doneCh:
				return
			}
		}
	}))
	t.Cleanup(func() {
		f.doneOnce.Do(func() { close(f.doneCh) })
		f.srv.Close()
	})
	return f
}

func (f *feeder) send(t *testing.T, raw []byte) {
	t.Helper()
	select {
	case f.sendCh <- raw:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out queueing frame to feeder")
	}
}

func (f *feeder) auth() (string, []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.authHeader, append([]byte(nil), f.announce...)
}

// waitConnected waits for the client's initial EventConnected.
func waitConnected(t *testing.T, log *eventLog) Event {
	t.Helper()
	var connected Event
	log.waitFor(t, "connected event", func(events []Event) bool {
		for _, e := range events {
			if e.Kind == EventConnected {
				connected = e
				return true
			}
		}
		return false
	})
	return connected
}

// waitNotice waits for an EventNotice with exact text.
func waitNotice(t *testing.T, log *eventLog, text string) {
	t.Helper()
	log.waitFor(t, "notice "+text, func(events []Event) bool {
		for _, e := range events {
			if e.Kind == EventNotice && e.Text == text {
				return true
			}
		}
		return false
	})
}

// waitMessage waits until an EventMessage with text is present.
func waitMessage(t *testing.T, log *eventLog, text string) Event {
	t.Helper()
	var found Event
	log.waitFor(t, "message "+text, func(events []Event) bool {
		for _, e := range events {
			if e.Kind == EventMessage && e.Text == text {
				found = e
				return true
			}
		}
		return false
	})
	return found
}

// waitForClientKey waits until the client holds a verified key for userID.
func waitForClientKey(t *testing.T, c *Client, userID string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		c.mu.Lock()
		m := c.members[userID]
		ok := m != nil && m.key != nil
		c.mu.Unlock()
		if ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for a verified key for %s", userID)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// messageTexts returns the text of every EventMessage in order.
func messageTexts(events []Event) []string {
	var out []string
	for _, e := range events {
		if e.Kind == EventMessage {
			out = append(out, e.Text)
		}
	}
	return out
}

func aliceHelloRoom1(t *testing.T) []byte {
	t.Helper()
	return buildHelloRaw(t, "room-1",
		helloMember{UserID: "user-a", Name: "Alice", Role: "creator", ConnID: "conn-a"},
		nil)
}

func TestRoomWebSocketURL(t *testing.T) {
	cases := []struct {
		base, room, want string
	}{
		{"https://coon.example.com", "room-1", "wss://coon.example.com/api/v1/chat/rooms/room-1/ws"},
		{"http://127.0.0.1:8787/", "room-2", "ws://127.0.0.1:8787/api/v1/chat/rooms/room-2/ws"},
		{"https://example.com/prefix/", "room-3", "wss://example.com/prefix/api/v1/chat/rooms/room-3/ws"},
		{"https://example.com/prefix", "room-4", "wss://example.com/prefix/api/v1/chat/rooms/room-4/ws"},
	}
	for _, tt := range cases {
		got, err := RoomWebSocketURL(tt.base, tt.room)
		if err != nil {
			t.Errorf("RoomWebSocketURL(%q, %q): %v", tt.base, tt.room, err)
			continue
		}
		if got != tt.want {
			t.Errorf("RoomWebSocketURL(%q, %q) = %q, want %q", tt.base, tt.room, got, tt.want)
		}
	}
	if _, err := RoomWebSocketURL("ftp://example.com", "r"); err == nil {
		t.Error("ftp base URL accepted")
	}
}

func TestClientConnectSendsBearerAndAnnouncement(t *testing.T) {
	roomID := "room-1"
	aliceID := newTestIdentity(t)
	hello := aliceHelloRoom1(t)
	f := newFeeder(t, hello)
	_, log, cancel, done := startTestClient(t, Config{
		BaseURL:  f.srv.URL,
		Token:    "test-token",
		RoomID:   roomID,
		Identity: aliceID,
	})
	connected := waitConnected(t, log)
	if connected.Name != "Alice" || connected.UserID != "user-a" || connected.ConnID != "conn-a" {
		t.Errorf("connected event = %+v", connected)
	}
	if connected.ExpiresAt <= 0 {
		t.Errorf("connected expiresAt = %d", connected.ExpiresAt)
	}

	auth, announceRaw := f.auth()
	if auth != "Bearer test-token" {
		t.Errorf("Authorization = %q, want Bearer test-token", auth)
	}
	if len(announceRaw) == 0 {
		t.Fatal("client did not send key.announce")
	}
	var announce keyAnnounceClientFrame
	if err := json.Unmarshal(announceRaw, &announce); err != nil {
		t.Fatalf("announce not JSON: %v", err)
	}
	if announce.V != 1 || announce.Type != "key.announce" || announce.Sid != aliceID.SIDString {
		t.Errorf("announce = %+v", announce)
	}
	if announce.HPKEPub != encodeBase64URL(aliceID.HPKEPub) || announce.SigPub != encodeBase64URL(aliceID.SigPub) {
		t.Errorf("announce public keys do not match identity")
	}
	dk, err := keyAnnouncement{Sid: announce.Sid, HPKEPub: announce.HPKEPub, SigPub: announce.SigPub, Sig: announce.Sig}.decode()
	if err != nil {
		t.Fatalf("announce shapes invalid: %v", err)
	}
	if !verifyKeyAnnouncement(roomID, "user-a", dk.sid, dk.hpkePub, dk.sigPub, dk.sig) {
		t.Error("announce signature did not verify")
	}

	cancel()
	if err := waitDone(t, done); err != nil {
		t.Errorf("Run returned %v after cancel, want nil", err)
	}
}

func TestClientHandshakeAuthAndRoomFailures(t *testing.T) {
	t.Run("unauthorized", func(t *testing.T) {
		relay := newTestRelay(t, "room-1", relayAlice)
		_, _, _, done := startTestClient(t, Config{BaseURL: relay.URL(), Token: "wrong-token", RoomID: "room-1"})
		if err := waitDone(t, done); !errors.Is(err, ErrUnauthorized) {
			t.Errorf("Run error = %v, want ErrUnauthorized", err)
		}
	})
	t.Run("room not found", func(t *testing.T) {
		relay := newTestRelay(t, "room-1", relayAlice)
		_, _, _, done := startTestClient(t, Config{BaseURL: relay.URL(), Token: relayAlice.token, RoomID: "room-missing"})
		if err := waitDone(t, done); !errors.Is(err, ErrRoomNotFound) {
			t.Errorf("Run error = %v, want ErrRoomNotFound", err)
		}
	})
	t.Run("forbidden upgrade", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusForbidden)
		}))
		t.Cleanup(srv.Close)
		_, _, _, done := startTestClient(t, Config{BaseURL: srv.URL, Token: "tok", RoomID: "room-1"})
		if err := waitDone(t, done); !errors.Is(err, ErrForbidden) {
			t.Errorf("Run error = %v, want ErrForbidden", err)
		}
	})
}

func TestClientNoRecipientsAndTooLarge(t *testing.T) {
	relay := newTestRelay(t, "room-1", relayAlice)
	client, log, cancel, done := startTestClient(t, Config{
		BaseURL: relay.URL(), Token: relayAlice.token, RoomID: "room-1",
	})
	waitConnected(t, log)

	if err := client.Send("hello"); !errors.Is(err, ErrNoRecipients) {
		t.Errorf("Send with no recipients error = %v, want ErrNoRecipients", err)
	}
	if err := client.Send(strings.Repeat("x", MaxPlaintextBytes+1)); !errors.Is(err, ErrMessageTooLarge) {
		t.Errorf("oversized Send error = %v, want ErrMessageTooLarge", err)
	}

	frames := relay.recentFrames()
	for _, raw := range frames {
		var header struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal(raw, &header)
		if header.Type == "msg" {
			t.Error("relay received a msg frame when nothing should have been sent")
		}
	}
	cancel()
	if err := waitDone(t, done); err != nil {
		t.Errorf("Run error = %v", err)
	}
}

func TestClientSendNotConnected(t *testing.T) {
	client, err := NewClient(Config{BaseURL: "http://127.0.0.1:1", Token: "t", RoomID: "room-1"})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	if err := client.Send("hello"); !errors.Is(err, ErrNotConnected) {
		t.Errorf("Send error = %v, want ErrNotConnected", err)
	}
}

func TestClientMessageValidationDedupAndMonotonicN(t *testing.T) {
	roomID := "room-1"
	aliceID := newTestIdentity(t)
	bobID := newTestIdentity(t)
	bobKey := makeKeyAnnouncement(t, roomID, "user-b", bobID)

	hello := buildHelloRaw(t, roomID,
		helloMember{UserID: "user-a", Name: "Alice", Role: "creator", ConnID: "conn-a"},
		[]helloMember{{UserID: "user-b", Name: "Bob", Role: "member", ConnID: "conn-b", Key: &bobKey}},
	)
	f := newFeeder(t, hello)
	client, log, cancel, done := startTestClient(t, Config{
		BaseURL: f.srv.URL, Token: "test-token", RoomID: roomID, Identity: aliceID,
	})
	waitConnected(t, log)
	waitForClientKey(t, client, "user-b")

	recipients := []testRecipient{{userID: "user-a", hpkePub: aliceID.HPKEPub}}
	msg1 := buildServerMsg(t, roomID, "user-b", "conn-b", bobID, recipients, 0, 100, fixedMsgID(0x11), []byte("one"))
	msg1Raw := marshalJSON(t, msg1)

	// 1. Valid first message.
	f.send(t, msg1Raw)
	got := waitMessage(t, log, "one")
	if got.Name != "Bob" || got.UserID != "user-b" || got.ConnID != "conn-b" || got.MsgID != fixedMsgID(0x11) {
		t.Errorf("message event = %+v", got)
	}

	// 2. Exact duplicate is ignored silently (not shown, no notice).
	f.send(t, msg1Raw)

	// 3. Next sequence number accepted.
	msg2 := buildServerMsg(t, roomID, "user-b", "conn-b", bobID, recipients, 1, 101, fixedMsgID(0x12), []byte("two"))
	f.send(t, marshalJSON(t, msg2))
	waitMessage(t, log, "two")
	if count := countEvents(log.snapshot(), EventMessage, "one"); count != 1 {
		t.Fatalf("exact duplicate was displayed %d times", count)
	}

	// 4. Conflicting duplicate: same (from, sid, msgId) with different content.
	conflict := buildServerMsg(t, roomID, "user-b", "conn-b", bobID, recipients, 2, 102, fixedMsgID(0x11), []byte("evil"))
	f.send(t, marshalJSON(t, conflict))
	waitNotice(t, log, "rejected a conflicting duplicate message")

	// 5. Non-increasing n with a fresh msgId.
	stale := buildServerMsg(t, roomID, "user-b", "conn-b", bobID, recipients, 1, 103, fixedMsgID(0x13), []byte("stale"))
	f.send(t, marshalJSON(t, stale))
	waitNotice(t, log, "rejected a replayed or out-of-order message")

	// 6. Bad signature.
	badSig := buildServerMsg(t, roomID, "user-b", "conn-b", bobID, recipients, 2, 104, fixedMsgID(0x14), []byte("bad-sig"))
	sigBytes, err := decodeBase64URLExact(badSig.Sig, SigBytes)
	if err != nil {
		t.Fatalf("decode sig: %v", err)
	}
	sigBytes[0] ^= 0x01
	badSig.Sig = encodeBase64URL(sigBytes)
	f.send(t, marshalJSON(t, badSig))
	waitNotice(t, log, "rejected a message with an invalid signature")

	// 7. Valid signature but tampered ciphertext (a malicious sender).
	tamper := buildServerMsg(t, roomID, "user-b", "conn-b", bobID, recipients, 2, 105, fixedMsgID(0x15), []byte("tamper"))
	ctBytes, err := decodeBase64URLRange(tamper.To[0].Ct, MinCiphertextBytes, MaxCiphertextBytes)
	if err != nil {
		t.Fatalf("decode ct: %v", err)
	}
	ctBytes[len(ctBytes)-1] ^= 0x01
	tamper.To[0].Ct = encodeBase64URL(ctBytes)
	transcript := MsgSignatureTranscript(roomID, "user-b", tamper.MsgID, bobID.SIDString, tamper.N, tamper.Ts,
		int(tamper.PlaintextBytes), []TranscriptRecipient{{UserID: "user-a", Ciphertext: ctBytes}})
	tamper.Sig = encodeBase64URL(bobID.signMessage(transcript))
	f.send(t, marshalJSON(t, tamper))
	waitNotice(t, log, "could not decrypt a message")

	// 8. Signature verifies but the sender's connection id does not match the
	// announced key's connection.
	mismatch := buildServerMsg(t, roomID, "user-b", "conn-wrong", bobID, recipients, 2, 106, fixedMsgID(0x16), []byte("conn"))
	f.send(t, marshalJSON(t, mismatch))
	waitNotice(t, log, "ignored a message from an unannounced sender")

	// 9. Frame not addressed to this client.
	notToMe := buildServerMsg(t, roomID, "user-b", "conn-b", bobID,
		[]testRecipient{{userID: "user-c", hpkePub: bobID.HPKEPub}}, 3, 107, fixedMsgID(0x17), []byte("other"))
	f.send(t, marshalJSON(t, notToMe))
	waitNotice(t, log, "ignored a message not addressed to this client")

	// 10. A later valid message still works.
	final := buildServerMsg(t, roomID, "user-b", "conn-b", bobID, recipients, 4, 108, fixedMsgID(0x18), []byte("final"))
	f.send(t, marshalJSON(t, final))
	waitMessage(t, log, "final")

	texts := messageTexts(log.snapshot())
	wantTexts := []string{"one", "two", "final"}
	if len(texts) != len(wantTexts) {
		t.Fatalf("displayed messages = %v, want %v", texts, wantTexts)
	}
	for i := range wantTexts {
		if texts[i] != wantTexts[i] {
			t.Errorf("displayed message %d = %q, want %q", i, texts[i], wantTexts[i])
		}
	}
	cancel()
	if err := waitDone(t, done); err != nil {
		t.Errorf("Run error = %v", err)
	}
}

func TestClientInvalidKeyAnnouncementIgnored(t *testing.T) {
	roomID := "room-1"
	aliceID := newTestIdentity(t)
	bobID := newTestIdentity(t)
	// Key announcement signed for a different user id: invalid for user-b.
	wrongKey := makeKeyAnnouncement(t, roomID, "user-other", bobID)
	hello := buildHelloRaw(t, roomID,
		helloMember{UserID: "user-a", Name: "Alice", Role: "creator", ConnID: "conn-a"},
		[]helloMember{{UserID: "user-b", Name: "Bob", Role: "member", ConnID: "conn-b", Key: &wrongKey}},
	)
	f := newFeeder(t, hello)
	client, log, cancel, done := startTestClient(t, Config{
		BaseURL: f.srv.URL, Token: "test-token", RoomID: roomID, Identity: aliceID,
	})
	waitConnected(t, log)
	waitNotice(t, log, "ignored a key announcement with an invalid signature")
	client.mu.Lock()
	bob := client.members["user-b"]
	badKey := bob != nil && bob.key != nil
	client.mu.Unlock()
	if badKey {
		t.Fatal("client stored a key with an invalid self-signature from hello")
	}

	// presence.key with a tampered signature is rejected too.
	key := makeKeyAnnouncement(t, roomID, "user-b", bobID)
	sig, _ := decodeBase64URLExact(key.Sig, SigBytes)
	sig[0] ^= 0x01
	key.Sig = encodeBase64URL(sig)
	f.send(t, marshalJSON(t, presenceKeyFrame{V: 1, Type: "presence.key", UserID: "user-b", ConnID: "conn-b", Key: key}))
	log.waitFor(t, "second invalid key notice", func(events []Event) bool {
		if countEvents(events, EventNotice, "ignored a key announcement with an invalid signature") >= 2 {
			return true
		}
		return false
	})

	// Because no key is trusted, a message from Bob is not decrypted.
	msg := buildServerMsg(t, roomID, "user-b", "conn-b", bobID,
		[]testRecipient{{userID: "user-a", hpkePub: aliceID.HPKEPub}}, 0, 100, fixedMsgID(0x21), []byte("hidden"))
	f.send(t, marshalJSON(t, msg))
	waitNotice(t, log, "ignored a message from an unannounced sender")
	if countEvents(log.snapshot(), EventMessage, "hidden") != 0 {
		t.Error("message from an unannounced key was displayed")
	}
	cancel()
	if err := waitDone(t, done); err != nil {
		t.Errorf("Run error = %v", err)
	}
}

func TestClientRejectsInvalidFramesAndNeverLogsContent(t *testing.T) {
	roomID := "room-1"
	aliceID := newTestIdentity(t)
	hello := aliceHelloRoom1(t)
	sentinel := "SENSITIVE_RAW_FRAME_CONTENT"

	srv := newWSHandlerServer(t, func(conn *websocket.Conn, _ *http.Request) {
		if err := conn.WriteMessage(websocket.TextMessage, hello); err != nil {
			return
		}
		if _, _, err := conn.ReadMessage(); err != nil {
			return
		}
		_ = conn.WriteMessage(websocket.BinaryMessage, []byte(sentinel))
		_ = conn.WriteMessage(websocket.TextMessage, []byte("{"+sentinel))
		_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"v":1,"type":"ping","x":"`+sentinel+`"}`))
		ack := marshalJSON(t, ackFrame{V: 1, Type: "ack", MsgID: fixedMsgID(0x31), At: 5})
		_ = conn.WriteMessage(websocket.TextMessage, ack)
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	})
	client, log, cancel, done := startTestClient(t, Config{
		BaseURL: srv.URL, Token: "test-token", RoomID: roomID, Identity: aliceID,
	})
	waitConnected(t, log)
	log.waitFor(t, "ack after invalid frames", func(events []Event) bool {
		for _, e := range events {
			if e.Kind == EventAck && e.MsgID == fixedMsgID(0x31) {
				return true
			}
		}
		return false
	})
	events := log.snapshot()
	notices := 0
	for _, e := range events {
		if e.Kind == EventNotice {
			notices++
		}
		if strings.Contains(e.Text, sentinel) || strings.Contains(e.Message, sentinel) {
			t.Errorf("event leaked raw frame content: %+v", e)
		}
	}
	if notices < 3 {
		t.Errorf("notices for binary/bad/unknown frames = %d, want >=3", notices)
	}
	// The connection is still alive: Send works with no recipients notice.
	if err := client.Send("x"); !errors.Is(err, ErrNoRecipients) {
		t.Errorf("Send after invalid frames error = %v, want ErrNoRecipients", err)
	}
	select {
	case err := <-done:
		t.Fatalf("Run returned early: %v", err)
	default:
	}
	cancel()
	if err := waitDone(t, done); err != nil {
		t.Errorf("Run error = %v", err)
	}
}

func TestClientCloseCodeHandling(t *testing.T) {
	roomID := "room-1"
	aliceID := newTestIdentity(t)

	closeWithCode := func(code int, reason string) *httptest.Server {
		hello := aliceHelloRoom1(t)
		return newWSHandlerServer(t, func(conn *websocket.Conn, _ *http.Request) {
			if err := conn.WriteMessage(websocket.TextMessage, hello); err != nil {
				return
			}
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
			_ = conn.WriteControl(websocket.CloseMessage,
				websocket.FormatCloseMessage(code, reason), time.Now().Add(time.Second))
			_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
			for {
				if _, _, err := conn.ReadMessage(); err != nil {
					return
				}
			}
		})
	}

	cases := []struct {
		name string
		code int
		want error
	}{
		{name: "4001 room closed", code: CloseRoomClosed, want: ErrRoomClosed},
		{name: "4002 replaced", code: CloseReplaced, want: ErrReplaced},
		{name: "4003 unsupported version", code: CloseUnsupportedVersion, want: ErrUnsupportedVersion},
		{name: "4004 removed", code: CloseRemoved, want: ErrRemoved},
		{name: "4008 bad frame or rate", code: CloseBadFrameOrRate, want: ErrProtocolClosed},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			srv := closeWithCode(tt.code, "")
			_, log, cancel, done := startTestClient(t, Config{
				BaseURL: srv.URL, Token: "test-token", RoomID: roomID, Identity: aliceID,
			})
			if err := waitDone(t, done); !errors.Is(err, tt.want) {
				t.Fatalf("Run error = %v, want %v", err, tt.want)
			}
			if len(log.snapshot()) == 0 {
				t.Error("no events emitted before terminal close")
			}
			cancel()
		})
	}

	t.Run("room.closed frame", func(t *testing.T) {
		hello := aliceHelloRoom1(t)
		srv := newWSHandlerServer(t, func(conn *websocket.Conn, _ *http.Request) {
			if err := conn.WriteMessage(websocket.TextMessage, hello); err != nil {
				return
			}
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
			raw := marshalJSON(t, roomClosedFrame{V: 1, Type: "room.closed", Reason: "expired"})
			_ = conn.WriteMessage(websocket.TextMessage, raw)
			_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
			for {
				if _, _, err := conn.ReadMessage(); err != nil {
					return
				}
			}
		})
		_, log, cancel, done := startTestClient(t, Config{
			BaseURL: srv.URL, Token: "test-token", RoomID: roomID, Identity: aliceID,
		})
		if err := waitDone(t, done); !errors.Is(err, ErrRoomClosed) {
			t.Fatalf("Run error = %v, want ErrRoomClosed", err)
		}
		found := false
		for _, e := range log.snapshot() {
			if e.Kind == EventRoomClosed && e.Reason == "expired" {
				found = true
			}
		}
		if !found {
			t.Errorf("room.closed expired event not emitted: %+v", log.snapshot())
		}
		cancel()
	})

	t.Run("error frame unsupported version is terminal", func(t *testing.T) {
		hello := aliceHelloRoom1(t)
		srv := newWSHandlerServer(t, func(conn *websocket.Conn, _ *http.Request) {
			if err := conn.WriteMessage(websocket.TextMessage, hello); err != nil {
				return
			}
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
			raw := marshalJSON(t, errorFrame{V: 1, Type: "error", Code: "UNSUPPORTED_VERSION", Message: "unsupported version"})
			_ = conn.WriteMessage(websocket.TextMessage, raw)
			_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
			for {
				if _, _, err := conn.ReadMessage(); err != nil {
					return
				}
			}
		})
		_, log, cancel, done := startTestClient(t, Config{
			BaseURL: srv.URL, Token: "test-token", RoomID: roomID, Identity: aliceID,
		})
		if err := waitDone(t, done); !errors.Is(err, ErrUnsupportedVersion) {
			t.Fatalf("Run error = %v, want ErrUnsupportedVersion", err)
		}
		hasErr := false
		for _, e := range log.snapshot() {
			if e.Kind == EventError && e.Code == "UNSUPPORTED_VERSION" {
				hasErr = true
			}
		}
		if !hasErr {
			t.Errorf("EventError UNSUPPORTED_VERSION not emitted: %+v", log.snapshot())
		}
		cancel()
	})

	t.Run("error frame non-fatal then ack", func(t *testing.T) {
		hello := aliceHelloRoom1(t)
		srv := newWSHandlerServer(t, func(conn *websocket.Conn, _ *http.Request) {
			if err := conn.WriteMessage(websocket.TextMessage, hello); err != nil {
				return
			}
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
			errRaw := marshalJSON(t, errorFrame{V: 1, Type: "error", Code: "BAD_FRAME", Message: "bad frame"})
			_ = conn.WriteMessage(websocket.TextMessage, errRaw)
			ackRaw := marshalJSON(t, ackFrame{V: 1, Type: "ack", MsgID: fixedMsgID(0x32), At: 9})
			_ = conn.WriteMessage(websocket.TextMessage, ackRaw)
			for {
				if _, _, err := conn.ReadMessage(); err != nil {
					return
				}
			}
		})
		_, log, cancel, done := startTestClient(t, Config{
			BaseURL: srv.URL, Token: "test-token", RoomID: roomID, Identity: aliceID,
		})
		waitConnected(t, log)
		log.waitFor(t, "error and ack events", func(events []Event) bool {
			sawErr, sawAck := false, false
			for _, e := range events {
				if e.Kind == EventError && e.Code == "BAD_FRAME" && e.Message == "bad frame" {
					sawErr = true
				}
				if e.Kind == EventAck && e.MsgID == fixedMsgID(0x32) {
					sawAck = true
				}
			}
			return sawErr && sawAck
		})
		cancel()
		if err := waitDone(t, done); err != nil {
			t.Errorf("Run error = %v", err)
		}
	})

	t.Run("server frame version 2 is rejected", func(t *testing.T) {
		hello := aliceHelloRoom1(t)
		srv := newWSHandlerServer(t, func(conn *websocket.Conn, _ *http.Request) {
			if err := conn.WriteMessage(websocket.TextMessage, hello); err != nil {
				return
			}
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
			_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"v":2,"type":"ack","msgId":"`+fixedMsgID(0x33)+`","at":1}`))
			_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
			for {
				if _, _, err := conn.ReadMessage(); err != nil {
					return
				}
			}
		})
		_, _, cancel, done := startTestClient(t, Config{
			BaseURL: srv.URL, Token: "test-token", RoomID: roomID, Identity: aliceID,
		})
		if err := waitDone(t, done); !errors.Is(err, ErrUnsupportedVersion) {
			t.Fatalf("Run error = %v, want ErrUnsupportedVersion", err)
		}
		cancel()
	})
}

func TestClientReconnectBackoffReusesKeysNoHistory(t *testing.T) {
	roomID := "room-1"
	aliceID := newTestIdentity(t)
	hello := aliceHelloRoom1(t)

	var (
		mu        sync.Mutex
		attempts  int
		announces [][]byte
	)
	srv := newWSHandlerServer(t, func(conn *websocket.Conn, _ *http.Request) {
		if err := conn.WriteMessage(websocket.TextMessage, hello); err != nil {
			return
		}
		_, data, err := conn.ReadMessage()
		if err != nil {
			return
		}
		mu.Lock()
		attempts++
		attempt := attempts
		announces = append(announces, append([]byte(nil), data...))
		mu.Unlock()
		if attempt == 1 {
			// Abrupt drop: triggers backoff and reconnect.
			_ = conn.UnderlyingConn().Close()
			return
		}
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	})
	_, log, cancel, done := startTestClient(t, Config{
		BaseURL:  srv.URL,
		Token:    "test-token",
		RoomID:   roomID,
		Identity: aliceID,
	})
	log.waitFor(t, "connected then reconnected", func(events []Event) bool {
		return hasEventKind(events, EventConnected) && hasEventKind(events, EventReconnected)
	})
	// Reconnected event explains that offline messages are not stored.
	var reconnected Event
	for _, e := range log.snapshot() {
		if e.Kind == EventReconnected {
			reconnected = e
		}
	}
	if reconnected.Text != "Reconnected. Messages sent while you were offline are not stored." {
		t.Errorf("reconnected text = %q", reconnected.Text)
	}

	mu.Lock()
	gotAttempts := attempts
	gotAnnounces := append([][]byte(nil), announces...)
	mu.Unlock()
	if gotAttempts < 2 {
		t.Fatalf("server attempts = %d, want at least 2", gotAttempts)
	}
	first, err := decodeClientAnnouncement(t, gotAnnounces[0])
	if err != nil {
		t.Fatalf("first announce: %v", err)
	}
	second, err := decodeClientAnnouncement(t, gotAnnounces[1])
	if err != nil {
		t.Fatalf("second announce: %v", err)
	}
	if first.Sid != second.Sid || first.Sid != aliceID.SIDString {
		t.Errorf("reconnect did not reuse sid: first=%s second=%s", first.Sid, second.Sid)
	}
	if first.Sig != second.Sig {
		t.Error("reconnect changed key announcement signature")
	}
	if countEvents(log.snapshot(), EventMessage, "") != 0 {
		t.Error("reconnect produced message history")
	}
	cancel()
	if err := waitDone(t, done); err != nil {
		t.Errorf("Run error = %v", err)
	}
}

// decodeClientAnnouncement decodes and validates a client key.announce frame.
func decodeClientAnnouncement(t *testing.T, raw []byte) (keyAnnounceClientFrame, error) {
	t.Helper()
	var frame keyAnnounceClientFrame
	if err := json.Unmarshal(raw, &frame); err != nil {
		return frame, err
	}
	if frame.V != ProtocolVersion || frame.Type != "key.announce" {
		return frame, errors.New("not a key.announce frame")
	}
	return frame, nil
}

func TestClientPresenceLifecycle(t *testing.T) {
	roomID := "room-1"
	aliceID := newTestIdentity(t)
	bobID := newTestIdentity(t)
	hello := aliceHelloRoom1(t)
	f := newFeeder(t, hello)
	client, log, cancel, done := startTestClient(t, Config{
		BaseURL: f.srv.URL, Token: "test-token", RoomID: roomID, Identity: aliceID,
	})
	waitConnected(t, log)

	bobMember := memberInfo{UserID: "user-b", Name: "Bob", Role: "member", ConnID: "conn-b"}
	f.send(t, marshalJSON(t, presenceJoinFrame{V: 1, Type: "presence.join", Member: bobMember}))
	log.waitFor(t, "bob join", func(events []Event) bool {
		for _, e := range events {
			if e.Kind == EventPresenceJoin && e.Name == "Bob" && e.ConnID == "conn-b" {
				return true
			}
		}
		return false
	})

	key := makeKeyAnnouncement(t, roomID, "user-b", bobID)
	f.send(t, marshalJSON(t, presenceKeyFrame{V: 1, Type: "presence.key", UserID: "user-b", ConnID: "conn-b", Key: key}))
	log.waitFor(t, "bob key", func(events []Event) bool {
		for _, e := range events {
			if e.Kind == EventPresenceKey && e.Name == "Bob" {
				return true
			}
		}
		return false
	})
	waitForClientKey(t, client, "user-b")

	// A second key for the same connection with different material warns.
	bobID2 := newTestIdentity(t)
	newKey := makeKeyAnnouncement(t, roomID, "user-b", bobID2)
	f.send(t, marshalJSON(t, presenceKeyFrame{V: 1, Type: "presence.key", UserID: "user-b", ConnID: "conn-b", Key: newKey}))
	waitNotice(t, log, "keys changed for Bob")

	f.send(t, marshalJSON(t, presenceLeaveFrame{V: 1, Type: "presence.leave", UserID: "user-b", ConnID: "conn-b", Reason: "left"}))
	log.waitFor(t, "bob leave", func(events []Event) bool {
		for _, e := range events {
			if e.Kind == EventPresenceLeave && e.Name == "Bob" && e.Reason == "left" {
				return true
			}
		}
		return false
	})
	if err := client.Send("after leave"); !errors.Is(err, ErrNoRecipients) {
		t.Errorf("Send after leave error = %v, want ErrNoRecipients", err)
	}
	cancel()
	if err := waitDone(t, done); err != nil {
		t.Errorf("Run error = %v", err)
	}
}

// TestClientContextCancelClosesCleanly verifies cancellation returns nil and
// closes the server-side socket.
func TestClientContextCancelClosesCleanly(t *testing.T) {
	roomID := "room-1"
	aliceID := newTestIdentity(t)
	hello := aliceHelloRoom1(t)
	serverDone := make(chan struct{}, 1)
	srv := newWSHandlerServer(t, func(conn *websocket.Conn, _ *http.Request) {
		if err := conn.WriteMessage(websocket.TextMessage, hello); err != nil {
			return
		}
		if _, _, err := conn.ReadMessage(); err != nil {
			return
		}
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				serverDone <- struct{}{}
				return
			}
		}
	})
	_, log, cancel, done := startTestClient(t, Config{
		BaseURL: srv.URL, Token: "test-token", RoomID: roomID, Identity: aliceID,
	})
	waitConnected(t, log)
	cancel()
	if err := waitDone(t, done); err != nil {
		t.Errorf("Run error = %v, want nil", err)
	}
	select {
	case <-serverDone:
	case <-time.After(3 * time.Second):
		t.Error("server connection was not closed after cancel")
	}
}
