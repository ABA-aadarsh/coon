package chats

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// EventKind identifies a protocol event delivered to Config.OnEvent.
type EventKind string

// Event kinds emitted by Client.
const (
	EventConnected     EventKind = "connected"
	EventReconnected   EventKind = "reconnected"
	EventPresenceJoin  EventKind = "presence.join"
	EventPresenceKey   EventKind = "presence.key"
	EventPresenceLeave EventKind = "presence.leave"
	EventMessage       EventKind = "message"
	EventSent          EventKind = "sent"
	EventAck           EventKind = "ack"
	EventNotice        EventKind = "notice"
	EventRoomClosed    EventKind = "room.closed"
	EventError         EventKind = "error"
)

// Event is one protocol event. Text is plaintext only for EventMessage and
// EventSent; Notice and Error text never carries frame content, ciphertext or
// keys.
type Event struct {
	Kind      EventKind
	Name      string
	UserID    string
	ConnID    string
	Text      string
	Code      string
	Message   string
	Reason    string
	MsgID     string
	ExpiresAt int64
}

// Failure sentinels. Commands map these to exit codes and short messages
// without ever printing frame or key material.
var (
	ErrNotConnected       = errors.New("not connected to the room")
	ErrNoRecipients       = errors.New("no other connected members with keys")
	ErrMessageTooLarge    = errors.New("message exceeds 8192 bytes")
	ErrTooManyRecipients  = errors.New("too many recipients")
	ErrRoomClosed         = errors.New("room closed")
	ErrReplaced           = errors.New("connection replaced by another connection")
	ErrRemoved            = errors.New("removed from room")
	ErrUnsupportedVersion = errors.New("server requires a newer protocol version; update coon")
	ErrProtocolClosed     = errors.New("connection closed by server (protocol or rate limit)")
	ErrProtocol           = errors.New("protocol error")
	ErrRoomNotFound       = errors.New("room not found or you are not a member")
	ErrUnauthorized       = errors.New("not logged in — run: coon login")
	ErrForbidden          = errors.New("not allowed to join this room")
)

// retryableError marks a failure that should trigger reconnect backoff.
type retryableError struct {
	err error
}

func (e *retryableError) Error() string { return e.err.Error() }

func (e *retryableError) Unwrap() error { return e.err }

// Config configures one chat protocol client.
type Config struct {
	// BaseURL is the server origin, e.g. "https://coon.example.com".
	BaseURL string
	// Token is the session bearer token sent on the WebSocket upgrade.
	Token string
	// RoomID is the room to join.
	RoomID string
	// OnEvent receives protocol events synchronously. It must not block.
	OnEvent func(Event)
	// Identity overrides the generated ephemeral keys (tests only).
	Identity *Identity
	// Rand overrides crypto/rand for sid/msgId generation (tests only).
	Rand io.Reader
	// MinBackoff and MaxBackoff tune reconnect delays; zero uses 500ms/15s.
	MinBackoff time.Duration
	MaxBackoff time.Duration
	// Now overrides the clock (tests only).
	Now func() time.Time
	// Dialer overrides the WebSocket dialer (tests only).
	Dialer *websocket.Dialer
}

// memberState is one connected member known to this client.
type memberState struct {
	userID string
	name   string
	role   string
	connID string
	key    *decodedKey
}

// peerRecipient is one send target with a verified announced key.
type peerRecipient struct {
	userID  string
	hpkePub []byte
}

// maxSeenMessages bounds the in-memory duplicate-suppression set.
const maxSeenMessages = 1024

// Client is the chat protocol state machine for one room session. It owns the
// ephemeral identity, presence/key map, send sequence counter, dedup state and
// the WebSocket connection lifecycle.
type Client struct {
	cfg      Config
	identity *Identity
	rnd      io.Reader
	now      func() time.Time
	minBack  time.Duration
	maxBack  time.Duration
	dialer   *websocket.Dialer

	mu                sync.Mutex
	conn              *websocket.Conn
	ready             bool
	selfUserID        string
	selfName          string
	selfConnID        string
	expiresAt         int64
	maxPlaintextBytes int
	members           map[string]*memberState
	nextN             int64
	seen              map[string][32]byte
	seenOrder         []string
	lastN             map[string]int64
	hadHello          bool

	writeMu sync.Mutex
}

// NewClient validates cfg, generates the ephemeral identity and returns a
// client ready for Run and Send.
func NewClient(cfg Config) (*Client, error) {
	if strings.TrimSpace(cfg.BaseURL) == "" {
		return nil, errors.New("chat: missing server URL")
	}
	if strings.TrimSpace(cfg.RoomID) == "" {
		return nil, errors.New("chat: missing room id")
	}
	rnd := cfg.Rand
	if rnd == nil {
		rnd = rand.Reader
	}
	id := cfg.Identity
	if id == nil {
		generated, err := GenerateIdentity(rnd)
		if err != nil {
			return nil, fmt.Errorf("chat: generate keys: %w", err)
		}
		id = generated
	} else if err := validateIdentity(id); err != nil {
		return nil, err
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	minBack := cfg.MinBackoff
	if minBack <= 0 {
		minBack = 500 * time.Millisecond
	}
	maxBack := cfg.MaxBackoff
	if maxBack <= 0 {
		maxBack = 15 * time.Second
	}
	if maxBack < minBack {
		maxBack = minBack
	}
	dialer := cfg.Dialer
	if dialer == nil {
		dialer = &websocket.Dialer{HandshakeTimeout: 10 * time.Second}
	}
	return &Client{
		cfg:               cfg,
		identity:          id,
		rnd:               rnd,
		now:               now,
		minBack:           minBack,
		maxBack:           maxBack,
		dialer:            dialer,
		members:           map[string]*memberState{},
		seen:              map[string][32]byte{},
		lastN:             map[string]int64{},
		maxPlaintextBytes: MaxPlaintextBytes,
	}, nil
}

// emit delivers one event to the configured callback.
func (c *Client) emit(e Event) {
	if c.cfg.OnEvent != nil {
		c.cfg.OnEvent(e)
	}
}

// emitNotice delivers a local notice whose text never contains frame content.
func (c *Client) emitNotice(text string) {
	c.emit(Event{Kind: EventNotice, Text: text})
}

// RoomWebSocketURL derives the room WebSocket URL from the server HTTP base URL.
func RoomWebSocketURL(baseURL, roomID string) (string, error) {
	u, err := url.Parse(strings.TrimRight(baseURL, "/"))
	if err != nil {
		return "", fmt.Errorf("chat: invalid server URL: %w", err)
	}
	switch u.Scheme {
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	default:
		return "", errors.New("chat: server URL must be http or https")
	}
	if u.Host == "" {
		return "", errors.New("chat: server URL has no host")
	}
	basePath := strings.TrimRight(u.EscapedPath(), "/")
	u.Path = basePath + "/api/v1/chat/rooms/" + url.PathEscape(roomID) + "/ws"
	u.RawPath = ""
	u.RawQuery = ""
	u.Fragment = ""
	return u.String(), nil
}

// Run connects, announces keys and processes frames until ctx is canceled or a
// terminal condition occurs. Unexpected disconnects reconnect with exponential
// backoff and jitter; there is no history replay.
func (c *Client) Run(ctx context.Context) error {
	attempt := 0
	notifiedFailure := false
	for {
		if ctx.Err() != nil {
			return nil
		}
		conn, err := c.dial(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if !isRetryableDial(err) {
				return err
			}
			if !notifiedFailure {
				c.emitNotice("connection failed; retrying")
				notifiedFailure = true
			}
			if !sleepCtx(ctx, c.backoff(attempt)) {
				return nil
			}
			attempt++
			continue
		}
		notifiedFailure = false
		started := c.now()
		err = c.serveConn(ctx, conn)
		if ctx.Err() != nil {
			return nil
		}
		if err == nil {
			return nil
		}
		if isTerminalRunError(err) {
			return err
		}
		if c.now().Sub(started) > 5*time.Second {
			attempt = 0
		}
		c.emitNotice("connection lost; reconnecting")
		if !sleepCtx(ctx, c.backoff(attempt)) {
			return nil
		}
		attempt++
	}
}

// dial opens one authenticated WebSocket upgrade.
func (c *Client) dial(ctx context.Context) (*websocket.Conn, error) {
	wsURL, err := RoomWebSocketURL(c.cfg.BaseURL, c.cfg.RoomID)
	if err != nil {
		return nil, err
	}
	header := http.Header{}
	if c.cfg.Token != "" {
		header.Set("Authorization", "Bearer "+c.cfg.Token)
	}
	conn, resp, err := c.dialer.DialContext(ctx, wsURL, header)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if resp != nil {
			switch resp.StatusCode {
			case http.StatusUnauthorized:
				return nil, ErrUnauthorized
			case http.StatusForbidden:
				return nil, ErrForbidden
			case http.StatusNotFound:
				return nil, ErrRoomNotFound
			case http.StatusTooManyRequests:
				return nil, &retryableError{err: fmt.Errorf("websocket handshake failed (HTTP %d)", resp.StatusCode)}
			}
			if resp.StatusCode >= 500 {
				return nil, &retryableError{err: fmt.Errorf("websocket handshake failed (HTTP %d)", resp.StatusCode)}
			}
			return nil, fmt.Errorf("websocket handshake failed (HTTP %d)", resp.StatusCode)
		}
		return nil, &retryableError{err: fmt.Errorf("websocket dial failed: %w", err)}
	}
	return conn, nil
}

// isRetryableDial reports whether a dial error should be retried with backoff.
func isRetryableDial(err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if errors.Is(err, ErrUnauthorized) || errors.Is(err, ErrForbidden) || errors.Is(err, ErrRoomNotFound) {
		return false
	}
	var re *retryableError
	return errors.As(err, &re)
}

// isTerminalRunError reports whether a serveConn error stops reconnection.
func isTerminalRunError(err error) bool {
	for _, target := range []error{
		ErrRoomClosed, ErrReplaced, ErrRemoved, ErrUnsupportedVersion,
		ErrProtocolClosed, ErrProtocol, ErrUnauthorized, ErrForbidden, ErrRoomNotFound,
	} {
		if errors.Is(err, target) {
			return true
		}
	}
	return false
}

// backoff returns an exponential delay with +/-25% jitter.
func (c *Client) backoff(attempt int) time.Duration {
	delay := c.minBack
	for i := 0; i < attempt && delay < c.maxBack; i++ {
		delay *= 2
		if delay > c.maxBack {
			delay = c.maxBack
		}
	}
	if delay <= 0 {
		return time.Millisecond
	}
	jitterSpan := delay / 4
	if jitterSpan <= 0 {
		return delay
	}
	var b [1]byte
	if _, err := io.ReadFull(rand.Reader, b[:]); err != nil {
		return delay
	}
	offset := time.Duration(int64(b[0])*int64(2*jitterSpan)/255) - jitterSpan
	result := delay + offset
	if result <= 0 {
		result = time.Millisecond
	}
	return result
}

// sleepCtx waits d or until ctx is done; it reports whether the delay elapsed.
func sleepCtx(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// serveConn runs one WebSocket connection: hello, key announcement, frame loop.
func (c *Client) serveConn(ctx context.Context, conn *websocket.Conn) error {
	stopClose := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stopClose()
	defer func() {
		_ = conn.Close()
		c.clearConn(conn)
	}()
	conn.SetReadLimit(MaxFrameBytes)

	// Wait for the presence snapshot.
	var hello *helloFrame
	for hello == nil {
		mt, data, err := conn.ReadMessage()
		if err != nil {
			return c.readError(ctx, err)
		}
		if mt != websocket.TextMessage {
			c.emitNotice("ignored a non-text frame")
			continue
		}
		frame, err := decodeServerFrame(data)
		if err != nil {
			if errors.Is(err, errUnsupportedVersion) {
				c.emit(Event{Kind: EventError, Code: "UNSUPPORTED_VERSION", Message: "protocol version mismatch"})
				return ErrUnsupportedVersion
			}
			c.emitNotice("ignored an invalid frame")
			continue
		}
		switch f := frame.(type) {
		case *helloFrame:
			if f.RoomID != c.cfg.RoomID {
				return fmt.Errorf("%w: unexpected room id", ErrProtocol)
			}
			hello = f
		case *roomClosedFrame:
			c.emit(Event{Kind: EventRoomClosed, Reason: f.Reason})
			return ErrRoomClosed
		case *errorFrame:
			c.emit(Event{Kind: EventError, Code: f.Code, Message: f.Message})
			if f.Code == "UNSUPPORTED_VERSION" {
				return ErrUnsupportedVersion
			}
		default:
			c.emitNotice("ignored a frame before hello")
		}
	}

	notices, reconnected := c.applyHello(hello, conn)
	for _, notice := range notices {
		c.emit(notice)
	}

	// Announce our public keys once per socket.
	sig := c.identity.signKeyAnnouncement(c.cfg.RoomID, c.selfUserID)
	payload, err := json.Marshal(keyAnnounceClientFrame{
		V:       ProtocolVersion,
		Type:    "key.announce",
		Sid:     c.identity.SIDString,
		HPKEPub: encodeBase64URL(c.identity.HPKEPub),
		SigPub:  encodeBase64URL(c.identity.SigPub),
		Sig:     encodeBase64URL(sig),
	})
	if err != nil {
		return fmt.Errorf("%w: encode key announcement", ErrProtocol)
	}
	if err := c.writeFrame(conn, payload); err != nil {
		return &retryableError{err: errors.New("failed to send key announcement")}
	}
	c.mu.Lock()
	if c.conn == conn {
		c.ready = true
	}
	selfName, selfID, selfConn, expires := c.selfName, c.selfUserID, c.selfConnID, c.expiresAt
	c.mu.Unlock()

	if reconnected {
		c.emit(Event{
			Kind:      EventReconnected,
			Name:      selfName,
			UserID:    selfID,
			ConnID:    selfConn,
			ExpiresAt: expires,
			Text:      "Reconnected. Messages sent while you were offline are not stored.",
		})
	} else {
		c.emit(Event{
			Kind:      EventConnected,
			Name:      selfName,
			UserID:    selfID,
			ConnID:    selfConn,
			ExpiresAt: expires,
		})
	}

	for {
		mt, data, err := conn.ReadMessage()
		if err != nil {
			return c.readError(ctx, err)
		}
		if mt != websocket.TextMessage {
			c.emitNotice("ignored a non-text frame")
			continue
		}
		frame, err := decodeServerFrame(data)
		if err != nil {
			if errors.Is(err, errUnsupportedVersion) {
				c.emit(Event{Kind: EventError, Code: "UNSUPPORTED_VERSION", Message: "protocol version mismatch"})
				_ = conn.WriteControl(websocket.CloseMessage,
					websocket.FormatCloseMessage(CloseUnsupportedVersion, "unsupported version"),
					time.Now().Add(time.Second))
				return ErrUnsupportedVersion
			}
			c.emitNotice("ignored an invalid frame")
			continue
		}
		switch f := frame.(type) {
		case *presenceJoinFrame:
			c.applyPresenceJoin(f)
		case *presenceKeyFrame:
			c.applyPresenceKey(f)
		case *presenceLeaveFrame:
			c.applyPresenceLeave(f)
		case *serverMsgFrame:
			c.applyMessage(f)
		case *ackFrame:
			c.emit(Event{Kind: EventAck, MsgID: f.MsgID})
		case *roomClosedFrame:
			c.emit(Event{Kind: EventRoomClosed, Reason: f.Reason})
			return ErrRoomClosed
		case *errorFrame:
			c.emit(Event{Kind: EventError, Code: f.Code, Message: f.Message})
			if f.Code == "UNSUPPORTED_VERSION" {
				return ErrUnsupportedVersion
			}
			if f.Code == "ROOM_CLOSED" {
				return ErrRoomClosed
			}
		case *helloFrame:
			c.emitNotice("ignored an unexpected hello frame")
		}
	}
}

// readError maps a WebSocket read failure to a sentinel or a retryable error.
func (c *Client) readError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return nil
	}
	var closeErr *websocket.CloseError
	if errors.As(err, &closeErr) {
		switch closeErr.Code {
		case CloseRoomClosed:
			c.emitNotice("room closed")
			return ErrRoomClosed
		case CloseReplaced:
			c.emitNotice("connection replaced by another connection")
			return ErrReplaced
		case CloseUnsupportedVersion:
			c.emit(Event{Kind: EventError, Code: "UNSUPPORTED_VERSION", Message: "protocol version mismatch"})
			return ErrUnsupportedVersion
		case CloseRemoved:
			c.emitNotice("removed from room")
			return ErrRemoved
		case CloseBadFrameOrRate:
			c.emitNotice("connection closed by server (protocol or rate limit)")
			return ErrProtocolClosed
		}
		return &retryableError{err: fmt.Errorf("connection closed (%d)", closeErr.Code)}
	}
	return &retryableError{err: errors.New("connection lost")}
}

// applyHello replaces presence state from a hello snapshot and reports whether
// this is a reconnection.
func (c *Client) applyHello(h *helloFrame, conn *websocket.Conn) ([]Event, bool) {
	var notices []Event
	c.mu.Lock()
	defer c.mu.Unlock()
	c.conn = conn
	c.ready = false
	c.selfUserID = h.You.UserID
	c.selfName = h.You.Name
	c.selfConnID = h.You.ConnID
	c.expiresAt = h.ExpiresAt
	c.maxPlaintextBytes = h.MaxPlaintextBytes
	members := make(map[string]*memberState, len(h.Members))
	for _, hm := range h.Members {
		m := &memberState{userID: hm.UserID, name: hm.Name, role: hm.Role, connID: hm.ConnID}
		if hm.Key != nil {
			dk, err := hm.Key.decode()
			if err == nil && verifyKeyAnnouncement(c.cfg.RoomID, hm.UserID, dk.sid, dk.hpkePub, dk.sigPub, dk.sig) {
				m.key = &dk
			} else {
				notices = append(notices, Event{Kind: EventNotice, Text: "ignored a key announcement with an invalid signature"})
			}
		}
		members[hm.UserID] = m
	}
	c.members = members
	reconnected := c.hadHello
	c.hadHello = true
	return notices, reconnected
}

// clearConn detaches a closed connection and drops stale presence.
func (c *Client) clearConn(conn *websocket.Conn) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn == conn {
		c.conn = nil
		c.ready = false
		c.members = map[string]*memberState{}
	}
}

// writeFrame serializes WebSocket text writes.
func (c *Client) writeFrame(conn *websocket.Conn, payload []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	return conn.WriteMessage(websocket.TextMessage, payload)
}

// applyPresenceJoin records a newly connected member.
func (c *Client) applyPresenceJoin(f *presenceJoinFrame) {
	m := f.Member
	c.mu.Lock()
	c.members[m.UserID] = &memberState{userID: m.UserID, name: m.Name, role: m.Role, connID: m.ConnID}
	c.mu.Unlock()
	name := displayName(m.Name, m.UserID)
	c.emit(Event{Kind: EventPresenceJoin, Name: name, UserID: m.UserID, ConnID: m.ConnID})
}

// applyPresenceKey verifies and records a member's announced keys.
func (c *Client) applyPresenceKey(f *presenceKeyFrame) {
	dk, err := f.Key.decode()
	if err != nil {
		c.emitNotice("ignored an invalid key announcement")
		return
	}
	if !verifyKeyAnnouncement(c.cfg.RoomID, f.UserID, dk.sid, dk.hpkePub, dk.sigPub, dk.sig) {
		c.emitNotice("ignored a key announcement with an invalid signature")
		return
	}
	c.mu.Lock()
	m := c.members[f.UserID]
	if m == nil || m.connID != f.ConnID {
		c.mu.Unlock()
		c.emitNotice("ignored a key announcement for an unknown connection")
		return
	}
	changed := m.key != nil && (m.key.sid != dk.sid ||
		!bytes.Equal(m.key.hpkePub, dk.hpkePub) ||
		!bytes.Equal(m.key.sigPub, dk.sigPub))
	m.key = &dk
	name := displayName(m.name, m.userID)
	c.mu.Unlock()
	if changed {
		c.emitNotice("keys changed for " + name)
	}
	c.emit(Event{Kind: EventPresenceKey, Name: name, UserID: f.UserID, ConnID: f.ConnID})
}

// applyPresenceLeave removes a disconnected member connection.
func (c *Client) applyPresenceLeave(f *presenceLeaveFrame) {
	c.mu.Lock()
	m := c.members[f.UserID]
	removed := false
	name := f.UserID
	if m != nil && m.connID == f.ConnID {
		name = displayName(m.name, m.userID)
		delete(c.members, f.UserID)
		removed = true
	}
	c.mu.Unlock()
	if !removed {
		return
	}
	c.emit(Event{Kind: EventPresenceLeave, Name: name, UserID: f.UserID, ConnID: f.ConnID, Reason: f.Reason})
}

// applyMessage verifies, deduplicates, decrypts and emits one incoming message.
func (c *Client) applyMessage(f *serverMsgFrame) {
	dm, err := decodeMessage(f)
	if err != nil {
		c.emitNotice("ignored an invalid message frame")
		return
	}

	c.mu.Lock()
	member := c.members[dm.from]
	if member == nil || member.connID != dm.fromConnID || member.key == nil {
		c.mu.Unlock()
		c.emitNotice("ignored a message from an unannounced sender")
		return
	}
	if dm.sid != member.key.sid {
		c.mu.Unlock()
		c.emitNotice("ignored a message with a mismatched session")
		return
	}
	transcript := dm.transcript(c.cfg.RoomID)
	if !verifyWithKey(member.key.sigPub, transcript, dm.sig) {
		c.mu.Unlock()
		c.emitNotice("rejected a message with an invalid signature")
		return
	}
	digest := sha256.Sum256(transcript)
	dedupKey := dm.from + "\x00" + dm.sid + "\x00" + dm.msgID
	if prev, seen := c.seen[dedupKey]; seen {
		c.mu.Unlock()
		if prev == digest {
			return // exact duplicate: ignore silently
		}
		c.emitNotice("rejected a conflicting duplicate message")
		return
	}
	seqKey := dm.from + "\x00" + dm.sid
	last, ok := c.lastN[seqKey]
	if !ok {
		last = -1
	}
	if dm.n <= last {
		c.mu.Unlock()
		c.emitNotice("rejected a replayed or out-of-order message")
		return
	}
	ct, ok := dm.ciphertextFor(c.selfUserID)
	if !ok {
		c.mu.Unlock()
		c.emitNotice("ignored a message not addressed to this client")
		return
	}
	info := HPKEInfo(c.cfg.RoomID, dm.msgID, dm.from, dm.sid, c.selfUserID, c.identity.HPKEPub)
	aad := HPKEAAD(c.cfg.RoomID, dm.msgID, dm.from, dm.sid, c.selfUserID, dm.n)
	plaintext, err := OpenBase(c.identity.HPKEPriv, ct, info, aad)
	if err != nil {
		c.mu.Unlock()
		c.emitNotice("could not decrypt a message")
		return
	}
	if len(plaintext) > MaxPlaintextBytes || len(plaintext) > c.maxPlaintextBytes || int64(len(plaintext)) != dm.plaintextBytes {
		c.mu.Unlock()
		c.emitNotice("rejected a message with an invalid plaintext size")
		return
	}
	c.recordSeenLocked(dedupKey, digest)
	c.lastN[seqKey] = dm.n
	senderName := displayName(member.name, dm.from)
	c.mu.Unlock()

	c.emit(Event{
		Kind:   EventMessage,
		Name:   senderName,
		UserID: dm.from,
		ConnID: dm.fromConnID,
		Text:   string(plaintext),
		MsgID:  dm.msgID,
	})
}

// recordSeenLocked inserts a seen-message key, keeping the set bounded.
func (c *Client) recordSeenLocked(key string, digest [32]byte) {
	if _, exists := c.seen[key]; !exists && len(c.seenOrder) >= maxSeenMessages {
		oldest := c.seenOrder[0]
		c.seenOrder = c.seenOrder[1:]
		delete(c.seen, oldest)
	}
	if _, exists := c.seen[key]; !exists {
		c.seenOrder = append(c.seenOrder, key)
	}
	c.seen[key] = digest
}

// verifyWithKey verifies an Ed25519 signature with strict key/signature sizes.
func verifyWithKey(sigPub, message, sig []byte) bool {
	if len(sigPub) != KeyBytes || len(sig) != SigBytes {
		return false
	}
	return ed25519.Verify(ed25519.PublicKey(sigPub), message, sig)
}

// Send encrypts one line to every other connected keyed member, signs the
// envelope and writes one msg frame. It emits EventSent only after the frame is
// written; ErrNoRecipients means nothing was sent.
func (c *Client) Send(text string) error {
	payloadText := []byte(text)
	if len(payloadText) > MaxPlaintextBytes {
		return ErrMessageTooLarge
	}

	c.mu.Lock()
	if c.conn == nil || !c.ready {
		c.mu.Unlock()
		return ErrNotConnected
	}
	conn := c.conn
	recipients := c.recipientsLocked()
	if len(recipients) == 0 {
		c.mu.Unlock()
		return ErrNoRecipients
	}
	if len(recipients) > MaxRecipients {
		c.mu.Unlock()
		return ErrTooManyRecipients
	}
	msgID, err := newMessageID(c.rnd)
	if err != nil {
		c.mu.Unlock()
		return fmt.Errorf("chat: generate message id: %w", err)
	}
	roomID := c.cfg.RoomID
	selfID := c.selfUserID
	selfName := c.selfName
	selfSID := c.identity.SIDString
	n := c.nextN
	ts := c.now().UnixMilli()
	if ts < 0 {
		ts = 0
	}
	if ts > maxSafeInteger {
		ts = maxSafeInteger
	}

	to := make([]wireRecipient, 0, len(recipients))
	transcriptRecipients := make([]TranscriptRecipient, 0, len(recipients))
	for _, r := range recipients {
		info := HPKEInfo(roomID, msgID, selfID, selfSID, r.userID, r.hpkePub)
		aad := HPKEAAD(roomID, msgID, selfID, selfSID, r.userID, n)
		sealed, err := SealBase(r.hpkePub, info, aad, payloadText)
		if err != nil {
			c.mu.Unlock()
			return errors.New("chat: encrypt message failed")
		}
		to = append(to, wireRecipient{UserID: r.userID, Ct: encodeBase64URL(sealed)})
		transcriptRecipients = append(transcriptRecipients, TranscriptRecipient{
			UserID:     r.userID,
			Ciphertext: sealed,
		})
	}
	transcript := MsgSignatureTranscript(roomID, selfID, msgID, selfSID, n, ts, len(payloadText), transcriptRecipients)
	sig := c.identity.signMessage(transcript)
	payload, err := json.Marshal(msgClientFrame{
		V:              ProtocolVersion,
		Type:           "msg",
		MsgID:          msgID,
		Sid:            selfSID,
		N:              n,
		Ts:             ts,
		PlaintextBytes: len(payloadText),
		To:             to,
		Sig:            encodeBase64URL(sig),
	})
	if err != nil {
		c.mu.Unlock()
		return fmt.Errorf("%w: encode message", ErrProtocol)
	}
	if len(payload) > MaxFrameBytes {
		c.mu.Unlock()
		return ErrMessageTooLarge
	}
	c.nextN = n + 1
	c.mu.Unlock()

	if err := c.writeFrame(conn, payload); err != nil {
		_ = conn.Close()
		return fmt.Errorf("%w: send failed", ErrNotConnected)
	}
	c.emit(Event{Kind: EventSent, Name: selfName, UserID: selfID, Text: text, MsgID: msgID})
	return nil
}

// recipientsLocked returns the other connected members with announced keys,
// sorted ascending by user ID.
func (c *Client) recipientsLocked() []peerRecipient {
	out := make([]peerRecipient, 0, len(c.members))
	for _, m := range c.members {
		if m.userID == c.selfUserID || m.key == nil {
			continue
		}
		out = append(out, peerRecipient{userID: m.userID, hpkePub: m.key.hpkePub})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].userID < out[j].userID })
	return out
}

// displayName picks a human label, falling back to the user id.
func displayName(name, userID string) string {
	if name != "" {
		return name
	}
	return userID
}
