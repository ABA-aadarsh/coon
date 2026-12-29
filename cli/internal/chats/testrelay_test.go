package chats

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// relayUser is one authenticated identity the fake relay recognises by token.
type relayUser struct {
	token  string
	userID string
	name   string
	role   string
}

// relayConn is one connected client on the fake relay.
type relayConn struct {
	relay   *testRelay
	conn    *websocket.Conn
	user    relayUser
	connID  string
	writeMu sync.Mutex
	// key is guarded by relay.mu.
	key *keyAnnouncement
}

func (rc *relayConn) writeText(raw []byte) error {
	rc.writeMu.Lock()
	defer rc.writeMu.Unlock()
	_ = rc.conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
	return rc.conn.WriteMessage(websocket.TextMessage, raw)
}

// testRelay is an in-memory fake chat relay speaking the server side of the
// wire contract: hello, presence join/key/leave, msg fan-out and ack. It
// records every client frame so tests can prove plaintext never reaches it.
type testRelay struct {
	t        *testing.T
	roomID   string
	expires  int64
	users    map[string]relayUser // token -> user
	mu       sync.Mutex
	conns    map[string]*relayConn
	byUser   map[string]*relayConn
	recorded [][]byte
	connSeq  int
	srv      *httptest.Server
	upgrader websocket.Upgrader
}

// newTestRelay starts a fake relay for roomID accepting the given users.
func newTestRelay(t *testing.T, roomID string, users ...relayUser) *testRelay {
	t.Helper()
	r := &testRelay{
		t:       t,
		roomID:  roomID,
		expires: time.Now().Add(time.Hour).UnixMilli(),
		users:   map[string]relayUser{},
		conns:   map[string]*relayConn{},
		byUser:  map[string]*relayConn{},
	}
	for _, u := range users {
		r.users[u.token] = u
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/chat/rooms/"+roomID+"/ws", r.serveWS)
	r.srv = httptest.NewServer(mux)
	t.Cleanup(r.srv.Close)
	return r
}

func (r *testRelay) URL() string { return r.srv.URL }

func (r *testRelay) serveWS(w http.ResponseWriter, req *http.Request) {
	auth := req.Header.Get("Authorization")
	token := strings.TrimPrefix(auth, "Bearer ")
	if token == auth || token == "" {
		writeRelayError(w, http.StatusUnauthorized, "UNAUTHORIZED", "unauthorized")
		return
	}
	user, ok := r.users[token]
	if !ok {
		writeRelayError(w, http.StatusUnauthorized, "UNAUTHORIZED", "unauthorized")
		return
	}
	conn, err := r.upgrader.Upgrade(w, req, nil)
	if err != nil {
		return
	}
	r.serveConn(conn, user)
}

func writeRelayError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `{"error":{"code":%q,"message":%q}}`, code, message)
}

func (r *testRelay) serveConn(conn *websocket.Conn, user relayUser) {
	rc := &relayConn{relay: r, conn: conn, user: user}
	r.mu.Lock()
	r.connSeq++
	rc.connID = fmt.Sprintf("conn-%d", r.connSeq)
	members := make([]helloMember, 0, len(r.conns))
	for _, existing := range r.conns {
		hm := helloMember{
			UserID: existing.user.userID,
			Name:   existing.user.name,
			Role:   existing.user.role,
			ConnID: existing.connID,
		}
		if existing.key != nil {
			k := *existing.key
			hm.Key = &k
		}
		members = append(members, hm)
	}
	r.conns[rc.connID] = rc
	r.byUser[user.userID] = rc
	r.mu.Unlock()

	hello := marshalJSON(r.t, helloFrame{
		V:                 ProtocolVersion,
		Type:              "hello",
		RoomID:            r.roomID,
		ExpiresAt:         r.expires,
		You:               memberInfo{UserID: user.userID, Name: user.name, Role: user.role, ConnID: rc.connID},
		Members:           members,
		MaxPlaintextBytes: MaxPlaintextBytes,
		MaxMembers:        MaxMembers,
	})
	if err := rc.writeText(hello); err != nil {
		r.dropConn(rc)
		return
	}
	join := marshalJSON(r.t, presenceJoinFrame{
		V:    1,
		Type: "presence.join",
		Member: memberInfo{
			UserID: user.userID, Name: user.name, Role: user.role, ConnID: rc.connID,
		},
	})
	r.broadcast(join, rc.connID)

	defer r.dropConn(rc)
	for {
		mt, data, err := conn.ReadMessage()
		if err != nil {
			return
		}
		if mt != websocket.TextMessage {
			continue
		}
		raw := append([]byte(nil), data...)
		r.mu.Lock()
		r.recorded = append(r.recorded, raw)
		r.mu.Unlock()

		var header struct {
			V    int    `json:"v"`
			Type string `json:"type"`
		}
		if err := json.Unmarshal(raw, &header); err != nil {
			continue
		}
		switch header.Type {
		case "key.announce":
			var k keyAnnouncement
			if err := json.Unmarshal(raw, &k); err != nil {
				continue
			}
			r.mu.Lock()
			rc.key = &k
			r.mu.Unlock()
			broadcast := marshalJSON(r.t, presenceKeyFrame{
				V: 1, Type: "presence.key", UserID: user.userID, ConnID: rc.connID, Key: k,
			})
			r.broadcast(broadcast, rc.connID)
		case "msg":
			var frame msgClientFrame
			if err := json.Unmarshal(raw, &frame); err != nil {
				continue
			}
			serverFrame := marshalJSON(r.t, serverMsgFrame{
				V:              1,
				Type:           "msg",
				From:           user.userID,
				FromConnID:     rc.connID,
				MsgID:          frame.MsgID,
				Sid:            frame.Sid,
				N:              frame.N,
				Ts:             frame.Ts,
				PlaintextBytes: int64(frame.PlaintextBytes),
				To:             frame.To,
				Sig:            frame.Sig,
				At:             time.Now().UnixMilli(),
			})
			targets := make([]*relayConn, 0, len(frame.To))
			r.mu.Lock()
			for _, recipient := range frame.To {
				if target := r.byUser[recipient.UserID]; target != nil {
					targets = append(targets, target)
				}
			}
			r.mu.Unlock()
			for _, target := range targets {
				_ = target.writeText(serverFrame)
			}
			ack := marshalJSON(r.t, ackFrame{V: 1, Type: "ack", MsgID: frame.MsgID, At: time.Now().UnixMilli()})
			_ = rc.writeText(ack)
		}
	}
}

func (r *testRelay) dropConn(rc *relayConn) {
	r.mu.Lock()
	current, ok := r.conns[rc.connID]
	if !ok || current != rc {
		r.mu.Unlock()
		return
	}
	delete(r.conns, rc.connID)
	if r.byUser[rc.user.userID] == rc {
		delete(r.byUser, rc.user.userID)
	}
	r.mu.Unlock()
	_ = rc.conn.Close()
	leave := marshalJSON(r.t, presenceLeaveFrame{
		V: 1, Type: "presence.leave", UserID: rc.user.userID, ConnID: rc.connID, Reason: "left",
	})
	r.broadcast(leave, rc.connID)
}

func (r *testRelay) broadcast(raw []byte, excludeConnID string) {
	r.mu.Lock()
	targets := make([]*relayConn, 0, len(r.conns))
	for id, rc := range r.conns {
		if id != excludeConnID {
			targets = append(targets, rc)
		}
	}
	r.mu.Unlock()
	for _, target := range targets {
		_ = target.writeText(raw)
	}
}

func (r *testRelay) recentFrames() [][]byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([][]byte, len(r.recorded))
	for i, raw := range r.recorded {
		out[i] = append([]byte(nil), raw...)
	}
	return out
}

func (r *testRelay) connCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.conns)
}

var (
	relayAlice = relayUser{token: "alice-token", userID: "user-alice", name: "Alice", role: "creator"}
	relayBob   = relayUser{token: "bob-token", userID: "user-bob", name: "Bob", role: "member"}
)

// eventLog records events delivered to Config.OnEvent for assertions.
type eventLog struct {
	mu     sync.Mutex
	events []Event
}

func (l *eventLog) add(e Event) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, e)
}

func (l *eventLog) snapshot() []Event {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]Event(nil), l.events...)
}

// waitFor polls until pred holds for the recorded event list or fails the test.
func (l *eventLog) waitFor(t *testing.T, desc string, pred func([]Event) bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		events := l.snapshot()
		if pred(events) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s; events: %+v", desc, events)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// hasEventKind reports whether the log contains an event of kind.
func hasEventKind(events []Event, kind EventKind) bool {
	for _, e := range events {
		if e.Kind == kind {
			return true
		}
	}
	return false
}

// countEvents counts events matching kind and (when non-empty) the given text.
func countEvents(events []Event, kind EventKind, text string) int {
	count := 0
	for _, e := range events {
		if e.Kind == kind && (text == "" || e.Text == text) {
			count++
		}
	}
	return count
}

// startTestClient builds and starts a protocol client with fast reconnect
// backoff, recording events into the returned log. Callers must read done or
// cancel the returned context.
func startTestClient(t *testing.T, cfg Config) (*Client, *eventLog, context.CancelFunc, chan error) {
	t.Helper()
	log := &eventLog{}
	userOnEvent := cfg.OnEvent
	cfg.OnEvent = func(e Event) {
		log.add(e)
		if userOnEvent != nil {
			userOnEvent(e)
		}
	}
	if cfg.MinBackoff == 0 {
		cfg.MinBackoff = 2 * time.Millisecond
	}
	if cfg.MaxBackoff == 0 {
		cfg.MaxBackoff = 10 * time.Millisecond
	}
	client, err := NewClient(cfg)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	done := make(chan error, 1)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { done <- client.Run(ctx) }()
	t.Cleanup(cancel)
	return client, log, cancel, done
}

// waitDone waits for Run to return within a short deadline.
func waitDone(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for client Run to return")
		return nil
	}
}
