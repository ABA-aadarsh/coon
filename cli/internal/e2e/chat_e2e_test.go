//go:build integration

package e2e

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/coon/cli/internal/api"
	"github.com/coon/cli/internal/chats"
)

// chatEventLog records client events so a test can wait for presence/message
// conditions without polling the live socket directly.
type chatEventLog struct {
	mu     sync.Mutex
	events []chats.Event
	notify chan struct{}
}

func newChatEventLog() *chatEventLog {
	return &chatEventLog{notify: make(chan struct{}, 1)}
}

func (l *chatEventLog) onEvent(e chats.Event) {
	l.mu.Lock()
	l.events = append(l.events, e)
	l.mu.Unlock()
	select {
	case l.notify <- struct{}{}:
	default:
	}
}

func (l *chatEventLog) waitFor(t *testing.T, what string, pred func(chats.Event) bool) chats.Event {
	t.Helper()
	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	for {
		l.mu.Lock()
		snapshot := append([]chats.Event(nil), l.events...)
		l.mu.Unlock()
		for _, e := range snapshot {
			if pred(e) {
				return e
			}
		}
		select {
		case <-l.notify:
		case <-deadline.C:
			t.Fatalf("timed out waiting for %s; events=%+v", what, snapshot)
			return chats.Event{}
		}
	}
}

// TestChatCrossLanguageRoundTrip exercises the real Worker + Durable Object
// from two real CLI protocol clients (owner creates the room, adds the seeded
// user, both connect over WebSockets, and a secret travels encrypted end to
// end). It closes the gap between the server's own tests and the CLI's fake
// relay test: both sides must agree on the wire contract.
func TestChatCrossLanguageRoundTrip(t *testing.T) {
	env := requireEnv(t)
	if env.URL == "" {
		t.Fatal("COON_E2E_URL is required when the integration tag is set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	owner := api.NewClient(env.URL)
	owner.Token = env.OwnerToken
	user := api.NewClient(env.URL)
	user.Token = env.UserToken

	room, err := owner.ChatCreateRoom(ctx, 600)
	if err != nil {
		t.Fatalf("create room: %v", err)
	}
	t.Cleanup(func() {
		_ = owner.ChatClose(context.Background(), room.ID)
	})
	if _, err := owner.ChatAddMember(ctx, room.ID, "e2e-user@test.dev"); err != nil {
		t.Fatalf("add member: %v", err)
	}

	aliceLog := newChatEventLog()
	alice, err := chats.NewClient(chats.Config{
		BaseURL: env.URL, Token: env.OwnerToken, RoomID: room.ID, OnEvent: aliceLog.onEvent,
	})
	if err != nil {
		t.Fatalf("owner chat client: %v", err)
	}
	aliceCtx, aliceCancel := context.WithCancel(ctx)
	aliceDone := make(chan error, 1)
	go func() { aliceDone <- alice.Run(aliceCtx) }()
	defer func() {
		aliceCancel()
		<-aliceDone
	}()

	bobLog := newChatEventLog()
	bob, err := chats.NewClient(chats.Config{
		BaseURL: env.URL, Token: env.UserToken, RoomID: room.ID, OnEvent: bobLog.onEvent,
	})
	if err != nil {
		t.Fatalf("member chat client: %v", err)
	}
	bobCtx, bobCancel := context.WithCancel(ctx)
	bobDone := make(chan error, 1)
	go func() { bobDone <- bob.Run(bobCtx) }()
	defer func() {
		bobCancel()
		<-bobDone
	}()

	// Both sockets are up and have each other's announced key.
	aliceLog.waitFor(t, "owner connected", func(e chats.Event) bool {
		return e.Kind == chats.EventConnected
	})
	bobLog.waitFor(t, "member connected", func(e chats.Event) bool {
		return e.Kind == chats.EventConnected
	})
	aliceLog.waitFor(t, "member key on owner", func(e chats.Event) bool {
		return e.Kind == chats.EventPresenceKey
	})
	bobLog.waitFor(t, "owner key on member", func(e chats.Event) bool {
		return e.Kind == chats.EventPresenceKey || e.Kind == chats.EventConnected
	})

	// Give the member client a moment to process hello's key for the owner;
	// Send itself reports ErrNoRecipients until that key is present.
	const secret = "e2e-chat-secret-$not-expanded-42"
	sendDeadline := time.Now().Add(5 * time.Second)
	for {
		err = alice.Send(secret)
		if err == nil {
			break
		}
		if time.Now().After(sendDeadline) {
			t.Fatalf("owner Send: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}

	got := bobLog.waitFor(t, "secret on member", func(e chats.Event) bool {
		return e.Kind == chats.EventMessage && e.Text == secret
	})
	if got.Text != secret {
		t.Fatalf("member message = %q, want %q", got.Text, secret)
	}

	// Admin listing sees metadata only, and close ends the room for everyone.
	adminList, err := owner.AdminChatRooms(ctx, 50, 0)
	if err != nil {
		t.Fatalf("admin chat list: %v", err)
	}
	found := false
	for _, r := range adminList.Rooms {
		if r.ID == room.ID {
			found = true
			if r.MemberCount != 2 {
				t.Errorf("memberCount = %d, want 2", r.MemberCount)
			}
		}
	}
	if !found {
		t.Fatalf("created room %s missing from admin list", room.ID)
	}
	if err := owner.ChatClose(ctx, room.ID); err != nil {
		t.Fatalf("close room: %v", err)
	}
	aliceLog.waitFor(t, "room closed", func(e chats.Event) bool {
		return e.Kind == chats.EventRoomClosed
	})
}
