package cli

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/coon/cli/internal/api"
	"github.com/coon/cli/internal/chats"
)

func TestChatCommandTree(t *testing.T) {
	root := NewRootCmd()
	for _, sub := range []string{"create", "list", "add", "remove", "extend", "close", "join"} {
		cmd, _, err := root.Find([]string{"chat", sub})
		if err != nil || cmd.Name() != sub {
			t.Errorf("chat %s not registered (err=%v)", sub, err)
		}
	}
	for _, sub := range []string{"list", "close"} {
		cmd, _, err := root.Find([]string{"admin", "chat", sub})
		if err != nil || cmd.Name() != sub {
			t.Errorf("admin chat %s not registered (err=%v)", sub, err)
		}
	}
}

func TestChatCreateDefaultAndTTL(t *testing.T) {
	var (
		gotPaths  []string
		gotAuth   string
		gotCreate map[string]any
	)
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"POST /api/v1/chat/rooms": func(w http.ResponseWriter, r *http.Request) {
			gotPaths = append(gotPaths, r.URL.Path)
			gotAuth = r.Header.Get("Authorization")
			decodeBody(t, r, &gotCreate)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"id":"room-1","creatorId":"u-1","status":"active","createdAt":1704067200000,"expiresAt":1704067800000,"members":[{"userId":"u-1","email":"alice@b.com","githubLogin":"alice","name":"Alice","addedAt":1704067200000}]}`)
		},
	})
	adminEnv(t, srv.URL)

	stdout, stderr, code := run(t, "chat", "create")
	if code != ExitOK {
		t.Fatalf("create exit = %d (stderr: %s)", code, stderr)
	}
	if gotCreate["ttlSeconds"] != float64(600) {
		t.Errorf("default ttlSeconds = %v, want 600", gotCreate["ttlSeconds"])
	}
	if gotAuth != "Bearer test-token" {
		t.Errorf("Authorization = %q", gotAuth)
	}
	for _, want := range []string{"created room room-1", "expires 2024-01-01T00:10:00Z", "members: alice@b.com"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("create stdout %q missing %q", stdout, want)
		}
	}

	gotCreate = nil
	stdout, stderr, code = run(t, "chat", "create", "--ttl", "30m")
	if code != ExitOK {
		t.Fatalf("create --ttl 30m exit = %d (stderr: %s)", code, stderr)
	}
	if gotCreate["ttlSeconds"] != float64(1800) {
		t.Errorf("ttlSeconds = %v, want 1800", gotCreate["ttlSeconds"])
	}
	if !strings.Contains(stdout, "created room room-1") {
		t.Errorf("create stdout = %q", stdout)
	}

	// Invalid durations are rejected locally before any request.
	before := len(gotPaths)
	for _, bad := range []string{"0s", "30s", "61m", "90m"} {
		_, stderr, code := run(t, "chat", "create", "--ttl", bad)
		if code != ExitFailure {
			t.Errorf("create --ttl %s exit = %d, want %d (stderr %s)", bad, code, ExitFailure, stderr)
		}
	}
	if len(gotPaths) != before {
		t.Errorf("invalid ttl values made HTTP requests: %v", gotPaths)
	}
}

func TestChatListAndJSON(t *testing.T) {
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET /api/v1/chat/rooms": jsonHandler(`{"rooms":[{"id":"room-1","creatorId":"u-1","role":"creator","createdAt":1704067200000,"expiresAt":1704067800000,"memberCount":2}]}`),
	})
	adminEnv(t, srv.URL)

	stdout, stderr, code := run(t, "chat", "list")
	if code != ExitOK {
		t.Fatalf("list exit = %d (stderr: %s)", code, stderr)
	}
	for _, want := range []string{"room", "role", "members", "expires", "room-1", "creator", "2", "2024-01-01T00:10:00Z"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("list stdout %q missing %q", stdout, want)
		}
	}

	stdout, stderr, code = run(t, "chat", "list", "--json")
	if code != ExitOK {
		t.Fatalf("list --json exit = %d (stderr: %s)", code, stderr)
	}
	var rooms api.ChatRoomsResponse
	if err := json.Unmarshal([]byte(stdout), &rooms); err != nil {
		t.Fatalf("--json output is not JSON: %v (%q)", err, stdout)
	}
	if len(rooms.Rooms) != 1 || rooms.Rooms[0].ID != "room-1" || rooms.Rooms[0].MemberCount != 2 || rooms.Rooms[0].Role != "creator" {
		t.Errorf("--json rooms = %+v", rooms)
	}
}

func TestChatAddAndConflict(t *testing.T) {
	var (
		gotBody map[string]any
		gotPath string
	)
	status := http.StatusCreated
	respBody := `{"member":{"userId":"u-2","email":"bob@b.com","githubLogin":"bob","name":"Bob","addedAt":1704067200000}}`
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"POST /api/v1/chat/rooms/room-1/members": func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			decodeBody(t, r, &gotBody)
			w.Header().Set("Content-Type", "application/json")
			if status >= 400 {
				w.WriteHeader(status)
				_, _ = io.WriteString(w, respBody)
				return
			}
			w.WriteHeader(status)
			_, _ = io.WriteString(w, respBody)
		},
	})
	adminEnv(t, srv.URL)

	stdout, stderr, code := run(t, "chat", "add", "room-1", "bob@b.com")
	if code != ExitOK {
		t.Fatalf("add exit = %d (stderr: %s)", code, stderr)
	}
	if gotPath != "/api/v1/chat/rooms/room-1/members" || gotBody["user"] != "bob@b.com" {
		t.Errorf("request path=%q body=%v", gotPath, gotBody)
	}
	if want := "added bob@b.com to room-1\n"; stdout != want {
		t.Errorf("stdout = %q, want %q", stdout, want)
	}

	status = http.StatusConflict
	respBody = `{"error":{"code":"CONFLICT","message":"already a member","details":{"reason":"already_member"}}}`
	_, stderr, code = run(t, "chat", "add", "room-1", "bob@b.com")
	if code != ExitConflict {
		t.Errorf("conflict exit = %d, want %d (stderr %s)", code, ExitConflict, stderr)
	}
	if !strings.Contains(stderr, "already_member") {
		t.Errorf("conflict stderr = %q, want reason detail", stderr)
	}
}

func TestChatRemoveResolvesMember(t *testing.T) {
	var (
		deletePaths []string
		membersGET  int
	)
	membersBody := `{"members":[
		{"userId":"11111111-1111-4111-8111-111111111111","email":"bob@b.com","githubLogin":"bobby","name":"Bob","addedAt":1},
		{"userId":"22222222-2222-4222-8222-222222222222","email":"carol@b.com","githubLogin":"carol","name":"Carol","addedAt":2}
	]}`
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"GET /api/v1/chat/rooms/room-1/members": func(w http.ResponseWriter, r *http.Request) {
			membersGET++
			jsonHandler(membersBody)(w, r)
		},
		"DELETE /api/v1/chat/rooms/room-1/members/11111111-1111-4111-8111-111111111111": func(w http.ResponseWriter, r *http.Request) {
			deletePaths = append(deletePaths, r.URL.Path)
			jsonHandler(`{"ok":true}`)(w, r)
		},
		"DELETE /api/v1/chat/rooms/room-1/members/22222222-2222-4222-8222-222222222222": func(w http.ResponseWriter, r *http.Request) {
			deletePaths = append(deletePaths, r.URL.Path)
			jsonHandler(`{"ok":true}`)(w, r)
		},
	})
	adminEnv(t, srv.URL)

	// Resolve by email (case-insensitive).
	stdout, stderr, code := run(t, "chat", "remove", "room-1", "BOB@b.com")
	if code != ExitOK {
		t.Fatalf("remove by email exit = %d (stderr: %s)", code, stderr)
	}
	if want := "removed bob@b.com from room-1\n"; stdout != want {
		t.Errorf("stdout = %q, want %q", stdout, want)
	}
	// Resolve by GitHub login.
	_, stderr, code = run(t, "chat", "remove", "room-1", "Carol")
	if code != ExitOK {
		t.Fatalf("remove by login exit = %d (stderr: %s)", code, stderr)
	}
	// Resolve by user id.
	_, stderr, code = run(t, "chat", "remove", "room-1", "11111111-1111-4111-8111-111111111111")
	if code != ExitOK {
		t.Fatalf("remove by id exit = %d (stderr: %s)", code, stderr)
	}
	if len(deletePaths) != 3 {
		t.Errorf("delete paths = %v, want 3", deletePaths)
	}

	// Unknown member is a local NOT_FOUND and makes no DELETE.
	before := len(deletePaths)
	_, stderr, code = run(t, "chat", "remove", "room-1", "nobody@b.com")
	if code != ExitFailure {
		t.Errorf("unknown member exit = %d, want %d (stderr %s)", code, ExitFailure, stderr)
	}
	if !strings.Contains(stderr, "NOT_FOUND") {
		t.Errorf("unknown member stderr = %q", stderr)
	}
	if len(deletePaths) != before {
		t.Errorf("unknown member made DELETE calls: %v", deletePaths)
	}
	if membersGET < 4 {
		t.Errorf("members endpoint called %d times, want 4", membersGET)
	}
}

func TestChatExtend(t *testing.T) {
	var gotBody map[string]any
	var gotPath string
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"POST /api/v1/chat/rooms/room-1/extend": func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			decodeBody(t, r, &gotBody)
			jsonHandler(`{"id":"room-1","creatorId":"u-1","status":"active","createdAt":1704067200000,"expiresAt":1704069000000,"members":[]}`)(w, r)
		},
	})
	adminEnv(t, srv.URL)

	stdout, stderr, code := run(t, "chat", "extend", "room-1", "30m")
	if code != ExitOK {
		t.Fatalf("extend exit = %d (stderr: %s)", code, stderr)
	}
	if gotPath != "/api/v1/chat/rooms/room-1/extend" || gotBody["ttlSeconds"] != float64(1800) {
		t.Errorf("request path=%q body=%v", gotPath, gotBody)
	}
	for _, want := range []string{"extended room room-1", "expires 2024-01-01T00:30:00Z"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("extend stdout %q missing %q", stdout, want)
		}
	}

	for _, bad := range []string{"not-a-duration", "61m", "30s"} {
		_, stderr, code := run(t, "chat", "extend", "room-1", bad)
		if code != ExitFailure {
			t.Errorf("extend %q exit = %d, want %d (stderr %s)", bad, code, ExitFailure, stderr)
		}
	}
}

func TestChatCloseAndAdminChat(t *testing.T) {
	var closePaths []string
	var adminQuery string
	var adminAuth string
	srv := newTestServer(t, map[string]http.HandlerFunc{
		"POST /api/v1/chat/rooms/room-1/close": func(w http.ResponseWriter, r *http.Request) {
			closePaths = append(closePaths, r.URL.Path)
			jsonHandler(`{"ok":true}`)(w, r)
		},
		"POST /api/v1/chat/rooms/room-2/close": func(w http.ResponseWriter, r *http.Request) {
			closePaths = append(closePaths, r.URL.Path)
			jsonHandler(`{"ok":true}`)(w, r)
		},
		"GET /api/v1/admin/chat/rooms": func(w http.ResponseWriter, r *http.Request) {
			adminQuery = r.URL.RawQuery
			adminAuth = r.Header.Get("Authorization")
			jsonHandler(`{"rooms":[{"id":"room-1","creatorId":"u-1","creatorEmail":"alice@b.com","createdAt":1704067200000,"expiresAt":1704067800000,"memberCount":3}],"nextOffset":2}`)(w, r)
		},
	})
	adminEnv(t, srv.URL)

	stdout, stderr, code := run(t, "chat", "close", "room-1")
	if code != ExitOK {
		t.Fatalf("chat close exit = %d (stderr: %s)", code, stderr)
	}
	if stdout != "closed room room-1\n" {
		t.Errorf("chat close stdout = %q", stdout)
	}

	stdout, stderr, code = run(t, "admin", "chat", "list", "--limit", "10", "--offset", "5")
	if code != ExitOK {
		t.Fatalf("admin chat list exit = %d (stderr: %s)", code, stderr)
	}
	if adminQuery != "limit=10&offset=5" {
		t.Errorf("admin chat query = %q", adminQuery)
	}
	if adminAuth != "Bearer test-token" {
		t.Errorf("admin chat auth = %q", adminAuth)
	}
	for _, want := range []string{"room", "creator", "members", "expires", "room-1", "alice@b.com", "3", "2024-01-01T00:10:00Z"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("admin chat list %q missing %q", stdout, want)
		}
	}

	stdout, stderr, code = run(t, "admin", "chat", "list", "--json")
	if code != ExitOK {
		t.Fatalf("admin chat list --json exit = %d (stderr: %s)", code, stderr)
	}
	var list api.AdminChatRoomsResponse
	if err := json.Unmarshal([]byte(stdout), &list); err != nil {
		t.Fatalf("admin chat list --json: %v (%q)", err, stdout)
	}
	if len(list.Rooms) != 1 || list.Rooms[0].CreatorEmail != "alice@b.com" || list.NextOffset == nil || *list.NextOffset != 2 {
		t.Errorf("admin chat list json = %+v", list)
	}

	stdout, stderr, code = run(t, "admin", "chat", "close", "room-2")
	if code != ExitOK {
		t.Fatalf("admin chat close exit = %d (stderr: %s)", code, stderr)
	}
	if stdout != "closed room room-2\n" {
		t.Errorf("admin chat close stdout = %q", stdout)
	}
	wantClosePaths := []string{"/api/v1/chat/rooms/room-1/close", "/api/v1/chat/rooms/room-2/close"}
	if len(closePaths) != len(wantClosePaths) || closePaths[0] != wantClosePaths[0] || closePaths[1] != wantClosePaths[1] {
		t.Errorf("close paths = %v, want %v", closePaths, wantClosePaths)
	}
}

// safeBuffer is a goroutine-safe output buffer for interactive join tests.
type safeBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *safeBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *safeBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func waitOutput(t *testing.T, b *safeBuffer, substr string) string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		out := b.String()
		if strings.Contains(out, substr) {
			return out
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for output %q; got %q", substr, out)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// joinServer builds an httptest WebSocket server for `chat join`.
func joinServer(t *testing.T, script func(conn *websocket.Conn, req *http.Request)) (*httptest.Server, chan string) {
	t.Helper()
	authCh := make(chan string, 1)
	upgrader := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/chat/rooms/room-1/ws" {
			http.NotFound(w, r)
			return
		}
		select {
		case authCh <- r.Header.Get("Authorization"):
		default:
		}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		script(conn, r)
	}))
	t.Cleanup(srv.Close)
	return srv, authCh
}

func writeHelloForJoin(t *testing.T, conn *websocket.Conn, members []map[string]any) {
	t.Helper()
	if members == nil {
		members = []map[string]any{}
	}
	hello := map[string]any{
		"v":         1,
		"type":      "hello",
		"roomId":    "room-1",
		"expiresAt": time.Now().Add(time.Hour).UnixMilli(),
		"you": map[string]any{
			"userId": "user-a", "name": "Alice", "role": "creator", "connId": "conn-a",
		},
		"members":           members,
		"maxPlaintextBytes": 8192,
		"maxMembers":        8,
	}
	raw, err := json.Marshal(hello)
	if err != nil {
		t.Errorf("marshal hello: %v", err)
		return
	}
	if err := conn.WriteMessage(websocket.TextMessage, raw); err != nil {
		t.Errorf("write hello: %v", err)
	}
}

func readAnnounce(t *testing.T, conn *websocket.Conn) map[string]any {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	mt, data, err := conn.ReadMessage()
	if err != nil {
		t.Errorf("read announce: %v", err)
		return nil
	}
	if mt != websocket.TextMessage {
		t.Errorf("announce message type = %d", mt)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Errorf("announce JSON: %v", err)
		return nil
	}
	if m["type"] != "key.announce" {
		t.Errorf("first client frame type = %v, want key.announce", m["type"])
	}
	_ = conn.SetReadDeadline(time.Time{})
	return m
}

func TestChatJoinQuitsCleanly(t *testing.T) {
	srv, authCh := joinServer(t, func(conn *websocket.Conn, _ *http.Request) {
		writeHelloForJoin(t, conn, nil)
		readAnnounce(t, conn)
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	})
	adminEnv(t, srv.URL)

	pr, pw := io.Pipe()
	cmd := NewRootCmd()
	cmd.SetArgs([]string{"chat", "join", "room-1"})
	cmd.SetIn(pr)
	out := &safeBuffer{}
	var errBuf bytes.Buffer
	cmd.SetOut(out)
	cmd.SetErr(&errBuf)
	done := make(chan error, 1)
	go func() { done <- cmd.Execute() }()

	waitOutput(t, out, "joined room room-1 as Alice")
	if _, err := io.WriteString(pw, "/quit\n"); err != nil {
		t.Fatalf("write quit: %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("join error = %v (stderr %s)", err, errBuf.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("join did not exit after /quit")
	}
	select {
	case auth := <-authCh:
		if auth != "Bearer test-token" {
			t.Errorf("WebSocket Authorization = %q, want Bearer test-token", auth)
		}
	default:
		t.Error("no WebSocket upgrade was attempted")
	}
}

func TestChatJoinNoRecipientsNotice(t *testing.T) {
	var (
		mu       sync.Mutex
		frames   []string
		serverOK = make(chan struct{})
	)
	srv, _ := joinServer(t, func(conn *websocket.Conn, _ *http.Request) {
		writeHelloForJoin(t, conn, nil)
		readAnnounce(t, conn)
		close(serverOK)
		for {
			mt, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			if mt == websocket.TextMessage {
				mu.Lock()
				frames = append(frames, string(data))
				mu.Unlock()
			}
		}
	})
	adminEnv(t, srv.URL)

	pr, pw := io.Pipe()
	cmd := NewRootCmd()
	cmd.SetArgs([]string{"chat", "join", "room-1"})
	cmd.SetIn(pr)
	out := &safeBuffer{}
	var errBuf bytes.Buffer
	cmd.SetOut(out)
	cmd.SetErr(&errBuf)
	done := make(chan error, 1)
	go func() { done <- cmd.Execute() }()

	waitOutput(t, out, "joined room room-1 as Alice")
	<-serverOK
	if _, err := io.WriteString(pw, "hello world\n"); err != nil {
		t.Fatalf("write stdin: %v", err)
	}
	waitOutput(t, out, "no other connected members with keys; message not sent")
	outStr := out.String()
	if strings.Contains(outStr, "Alice: hello world") {
		t.Error("join showed an unsent line as sent")
	}
	if _, err := io.WriteString(pw, "/quit\n"); err != nil {
		t.Fatalf("write quit: %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("join error = %v (stderr %s)", err, errBuf.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("join did not exit after /quit")
	}
	mu.Lock()
	gotFrames := append([]string(nil), frames...)
	mu.Unlock()
	for _, raw := range gotFrames {
		var m map[string]any
		_ = json.Unmarshal([]byte(raw), &m)
		if m["type"] == "msg" {
			t.Errorf("join sent a msg frame with no recipients: %s", raw)
		}
	}
}

func TestChatJoinReceivesAndShowsMessage(t *testing.T) {
	bobID, err := chats.GenerateIdentity(nil)
	if err != nil {
		t.Fatalf("generate bob identity: %v", err)
	}
	const (
		roomID  = "room-1"
		msgID   = "AAAAAAAAAAAAAAAAAAAAAA"
		msgText = "hello from bob"
	)
	bobKeySig := ed25519.Sign(bobID.SigPriv, chats.KeyTranscript(roomID, "user-b", bobID.SIDString, bobID.HPKEPub, bobID.SigPub))
	bobKey := map[string]any{
		"sid":     bobID.SIDString,
		"hpkePub": base64.RawURLEncoding.EncodeToString(bobID.HPKEPub),
		"sigPub":  base64.RawURLEncoding.EncodeToString(bobID.SigPub),
		"sig":     base64.RawURLEncoding.EncodeToString(bobKeySig),
	}
	srv, _ := joinServer(t, func(conn *websocket.Conn, _ *http.Request) {
		writeHelloForJoin(t, conn, []map[string]any{{
			"userId": "user-b", "name": "Bob", "role": "member", "connId": "conn-b", "key": bobKey,
		}})
		announce := readAnnounce(t, conn)
		alicePub, err := base64.RawURLEncoding.DecodeString(announce["hpkePub"].(string))
		if err != nil {
			t.Errorf("decode announce hpkePub: %v", err)
			return
		}
		joinRaw, _ := json.Marshal(map[string]any{
			"v": 1, "type": "presence.join",
			"member": map[string]any{"userId": "user-c", "name": "Carol", "role": "member", "connId": "conn-c"},
		})
		if err := conn.WriteMessage(websocket.TextMessage, joinRaw); err != nil {
			t.Errorf("write presence.join: %v", err)
			return
		}
		info := chats.HPKEInfo(roomID, msgID, "user-b", bobID.SIDString, "user-a", alicePub)
		aad := chats.HPKEAAD(roomID, msgID, "user-b", bobID.SIDString, "user-a", 0)
		sealed, err := chats.SealBase(alicePub, info, aad, []byte(msgText))
		if err != nil {
			t.Errorf("seal message: %v", err)
			return
		}
		transcript := chats.MsgSignatureTranscript(roomID, "user-b", msgID, bobID.SIDString, 0, 1, len(msgText),
			[]chats.TranscriptRecipient{{UserID: "user-a", Ciphertext: sealed}})
		sig := ed25519.Sign(bobID.SigPriv, transcript)
		msgRaw, _ := json.Marshal(map[string]any{
			"v":              1,
			"type":           "msg",
			"from":           "user-b",
			"fromConnId":     "conn-b",
			"msgId":          msgID,
			"sid":            bobID.SIDString,
			"n":              0,
			"ts":             1,
			"plaintextBytes": len(msgText),
			"to":             []map[string]any{{"userId": "user-a", "ct": base64.RawURLEncoding.EncodeToString(sealed)}},
			"sig":            base64.RawURLEncoding.EncodeToString(sig),
			"at":             1,
		})
		if err := conn.WriteMessage(websocket.TextMessage, msgRaw); err != nil {
			t.Errorf("write msg: %v", err)
			return
		}
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	})
	adminEnv(t, srv.URL)

	pr, pw := io.Pipe()
	cmd := NewRootCmd()
	cmd.SetArgs([]string{"chat", "join", "room-1"})
	cmd.SetIn(pr)
	out := &safeBuffer{}
	var errBuf bytes.Buffer
	cmd.SetOut(out)
	cmd.SetErr(&errBuf)
	done := make(chan error, 1)
	go func() { done <- cmd.Execute() }()

	waitOutput(t, out, "joined room room-1 as Alice")
	waitOutput(t, out, "* Carol joined")
	waitOutput(t, out, "Bob: hello from bob")
	if _, err := io.WriteString(pw, "/quit\n"); err != nil {
		t.Fatalf("write quit: %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("join error = %v (stderr %s)", err, errBuf.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("join did not exit after /quit")
	}
}

func TestChatJoinUnauthorizedExit2(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":{"code":"UNAUTHORIZED","message":"unauthorized"}}`)
	}))
	t.Cleanup(srv.Close)
	adminEnv(t, srv.URL)

	pr, pw := io.Pipe()
	defer func() { _ = pw.Close() }()
	cmd := NewRootCmd()
	cmd.SetArgs([]string{"chat", "join", "room-1"})
	cmd.SetIn(pr)
	out := &safeBuffer{}
	var errBuf bytes.Buffer
	cmd.SetOut(out)
	cmd.SetErr(&errBuf)
	err := cmd.Execute()
	code := ExitCodeFor(err)
	if code != ExitAuth {
		t.Errorf("join unauthorized exit = %d, want %d (stderr %s)", code, ExitAuth, errBuf.String())
	}
	if err == nil || !strings.Contains(err.Error(), "not logged in") {
		t.Errorf("join unauthorized error = %v", err)
	}
}
