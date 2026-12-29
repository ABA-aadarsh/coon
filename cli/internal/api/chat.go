package api

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
)

// The chat surface from the Sprint 2 implementation contract
// (plans/sprint-2/04-implementation-contract.md, "Wire contract"). Every method
// is a thin typed wrapper over Do; shapes carry the server's exact camelCase
// JSON and errors keep the *Error envelope.

// ChatMember is one room member as chat endpoints return it (TChatMember).
// Email, GitHubLogin and Name may be empty for an unclaimed slot.
type ChatMember struct {
	UserID      string `json:"userId"`
	Email       string `json:"email"`
	GitHubLogin string `json:"githubLogin"`
	Name        string `json:"name"`
	AddedAt     int64  `json:"addedAt"`
}

// Display names the member by email, falling back to the GitHub login, the
// display name and finally the user id.
func (m ChatMember) Display() string {
	switch {
	case m.Email != "":
		return m.Email
	case m.GitHubLogin != "":
		return m.GitHubLogin
	case m.Name != "":
		return m.Name
	default:
		return m.UserID
	}
}

// ChatRoom is TChatRoom: the full room view returned by create and extend.
type ChatRoom struct {
	ID        string       `json:"id"`
	CreatorID string       `json:"creatorId"`
	Status    string       `json:"status"`
	CreatedAt int64        `json:"createdAt"`
	ExpiresAt int64        `json:"expiresAt"`
	Members   []ChatMember `json:"members"`
}

// ChatRoomSummary is one entry of GET /api/v1/chat/rooms.
type ChatRoomSummary struct {
	ID          string `json:"id"`
	CreatorID   string `json:"creatorId"`
	Role        string `json:"role"`
	CreatedAt   int64  `json:"createdAt"`
	ExpiresAt   int64  `json:"expiresAt"`
	MemberCount int    `json:"memberCount"`
}

// ChatRoomsResponse is GET /api/v1/chat/rooms.
type ChatRoomsResponse struct {
	Rooms []ChatRoomSummary `json:"rooms"`
}

// ChatMembersResponse is GET /api/v1/chat/rooms/:roomId/members.
type ChatMembersResponse struct {
	Members []ChatMember `json:"members"`
}

// chatMemberResponse is POST /api/v1/chat/rooms/:roomId/members.
type chatMemberResponse struct {
	Member ChatMember `json:"member"`
}

// AdminChatRoom is one active room in GET /api/v1/admin/chat/rooms: metadata
// only, never keys or messages.
type AdminChatRoom struct {
	ID           string `json:"id"`
	CreatorID    string `json:"creatorId"`
	CreatorEmail string `json:"creatorEmail"`
	CreatedAt    int64  `json:"createdAt"`
	ExpiresAt    int64  `json:"expiresAt"`
	MemberCount  int    `json:"memberCount"`
}

// AdminChatRoomsResponse is GET /api/v1/admin/chat/rooms. NextOffset is null
// on the last page.
type AdminChatRoomsResponse struct {
	Rooms      []AdminChatRoom `json:"rooms"`
	NextOffset *int            `json:"nextOffset"`
}

// ChatCreateRoom creates a room with the caller as creator. ttlSeconds <= 0
// omits the field so the server applies its 600s default.
func (c *Client) ChatCreateRoom(ctx context.Context, ttlSeconds int) (ChatRoom, error) {
	body := struct {
		TTLSeconds int `json:"ttlSeconds,omitempty"`
	}{TTLSeconds: ttlSeconds}
	var out ChatRoom
	if err := c.Do(ctx, http.MethodPost, "/api/v1/chat/rooms", body, &out); err != nil {
		return ChatRoom{}, err
	}
	return out, nil
}

// ChatListRooms lists active rooms where the caller is a member.
func (c *Client) ChatListRooms(ctx context.Context) (ChatRoomsResponse, error) {
	var out ChatRoomsResponse
	if err := c.Do(ctx, http.MethodGet, "/api/v1/chat/rooms", nil, &out); err != nil {
		return ChatRoomsResponse{}, err
	}
	return out, nil
}

// ChatMembers lists the members of an active room the caller belongs to.
func (c *Client) ChatMembers(ctx context.Context, roomID string) (ChatMembersResponse, error) {
	path := "/api/v1/chat/rooms/" + url.PathEscape(roomID) + "/members"
	var out ChatMembersResponse
	if err := c.Do(ctx, http.MethodGet, path, nil, &out); err != nil {
		return ChatMembersResponse{}, err
	}
	return out, nil
}

// ChatAddMember adds a user resolved by exact email or GitHub login (creator
// only).
func (c *Client) ChatAddMember(ctx context.Context, roomID, user string) (ChatMember, error) {
	body := struct {
		User string `json:"user"`
	}{User: user}
	path := "/api/v1/chat/rooms/" + url.PathEscape(roomID) + "/members"
	var out chatMemberResponse
	if err := c.Do(ctx, http.MethodPost, path, body, &out); err != nil {
		return ChatMember{}, err
	}
	return out.Member, nil
}

// ChatRemoveMember removes a member by user id (creator only).
func (c *Client) ChatRemoveMember(ctx context.Context, roomID, userID string) error {
	path := "/api/v1/chat/rooms/" + url.PathEscape(roomID) + "/members/" + url.PathEscape(userID)
	return c.Do(ctx, http.MethodDelete, path, nil, nil)
}

// ChatExtend sets a new total lifetime from creation in seconds (creator only:
// strictly greater than current lifetime and at most 3600).
func (c *Client) ChatExtend(ctx context.Context, roomID string, ttlSeconds int) (ChatRoom, error) {
	body := struct {
		TTLSeconds int `json:"ttlSeconds"`
	}{TTLSeconds: ttlSeconds}
	path := "/api/v1/chat/rooms/" + url.PathEscape(roomID) + "/extend"
	var out ChatRoom
	if err := c.Do(ctx, http.MethodPost, path, body, &out); err != nil {
		return ChatRoom{}, err
	}
	return out, nil
}

// ChatClose closes a room for everyone (creator, admin or owner).
func (c *Client) ChatClose(ctx context.Context, roomID string) error {
	path := "/api/v1/chat/rooms/" + url.PathEscape(roomID) + "/close"
	return c.Do(ctx, http.MethodPost, path, nil, nil)
}

// AdminChatRooms lists all active rooms with metadata only (admin or owner).
func (c *Client) AdminChatRooms(ctx context.Context, limit, offset int) (AdminChatRoomsResponse, error) {
	q := url.Values{}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	if offset > 0 {
		q.Set("offset", strconv.Itoa(offset))
	}
	path := "/api/v1/admin/chat/rooms"
	if encoded := q.Encode(); encoded != "" {
		path += "?" + encoded
	}
	var out AdminChatRoomsResponse
	if err := c.Do(ctx, http.MethodGet, path, nil, &out); err != nil {
		return AdminChatRoomsResponse{}, err
	}
	return out, nil
}
