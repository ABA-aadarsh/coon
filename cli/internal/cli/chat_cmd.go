package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/coon/cli/internal/api"
	"github.com/coon/cli/internal/chats"
	"github.com/coon/cli/internal/project"
)

// chatAPI bundles the resolved server, an authenticated client and the
// command's output streams for the `coon chat` commands.
type chatAPI struct {
	cmd    *cobra.Command
	client *api.Client
}

// newChatAPI resolves the server and requires a valid local session, matching
// newAdminAPI's auth behaviour.
func newChatAPI(cmd *cobra.Command) (*chatAPI, error) {
	srv, err := resolveServer(cmd)
	if err != nil {
		return nil, err
	}
	sess, err := loadValidSession(srv.Name)
	if err != nil {
		return nil, err
	}
	client := newAPIClient(cmd, srv.URL)
	client.Token = sess.Token
	return &chatAPI{cmd: cmd, client: client}, nil
}

func (a *chatAPI) out() io.Writer { return a.cmd.OutOrStdout() }

func (a *chatAPI) ctx() context.Context { return a.cmd.Context() }

// Chat duration limits: the wire allows 60..3600 seconds; the CLI default is
// 10 minutes and the maximum 60 minutes.
const (
	defaultChatTTL = 10 * time.Minute
	minChatTTL     = time.Minute
	maxChatTTL     = 60 * time.Minute
)

// chatTTLSeconds converts a duration to the integer seconds the API expects,
// rejecting values outside the contract's 60..3600 second range.
func chatTTLSeconds(d time.Duration) (int, error) {
	if d < minChatTTL || d > maxChatTTL {
		return 0, fmt.Errorf("duration must be between %s and %s", minChatTTL, maxChatTTL)
	}
	if d%time.Second != 0 {
		return 0, errors.New("duration must be a whole number of seconds")
	}
	return int(d / time.Second), nil
}

// newChatCmd builds the `coon chat` command tree for the terminal chat client.
func newChatCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "chat",
		Short: "Create and join ephemeral end-to-end encrypted chat rooms",
	}
	cmd.AddCommand(
		newChatCreateCmd(),
		newChatListCmd(),
		newChatAddCmd(),
		newChatRemoveCmd(),
		newChatExtendCmd(),
		newChatCloseCmd(),
		newChatJoinCmd(),
	)
	return cmd
}

func newChatCreateCmd() *cobra.Command {
	var ttl time.Duration
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create an ephemeral chat room",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			seconds, err := chatTTLSeconds(ttl)
			if err != nil {
				return failure(err)
			}
			a, err := newChatAPI(cmd)
			if err != nil {
				return failure(err)
			}
			room, err := a.client.ChatCreateRoom(a.ctx(), seconds)
			if err != nil {
				return failure(err)
			}
			displays := make([]string, 0, len(room.Members))
			for _, m := range room.Members {
				displays = append(displays, m.Display())
			}
			fmt.Fprintf(a.out(), "created room %s\n", room.ID)
			fmt.Fprintf(a.out(), "expires %s\n", formatTimestamp(room.ExpiresAt))
			fmt.Fprintf(a.out(), "members: %s\n", strings.Join(displays, ", "))
			return nil
		},
	}
	cmd.Flags().DurationVar(&ttl, "ttl", defaultChatTTL, "room lifetime (default 10m, max 60m)")
	return cmd
}

func newChatListCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List active rooms you are a member of",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			a, err := newChatAPI(cmd)
			if err != nil {
				return failure(err)
			}
			rooms, err := a.client.ChatListRooms(a.ctx())
			if err != nil {
				return failure(err)
			}
			if asJSON {
				return writeJSON(a.out(), rooms)
			}
			rows := [][]string{{"room", "role", "members", "expires"}}
			for _, r := range rooms.Rooms {
				rows = append(rows, []string{
					r.ID, r.Role, strconv.Itoa(r.MemberCount), formatTimestamp(r.ExpiresAt),
				})
			}
			return writeRows(a.out(), rows)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, jsonFlagUsage)
	return cmd
}

func newChatAddCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "add <roomId> <email-or-github-login>",
		Short: "Add a member to a room you created",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := newChatAPI(cmd)
			if err != nil {
				return failure(err)
			}
			member, err := a.client.ChatAddMember(a.ctx(), args[0], args[1])
			if err != nil {
				return failure(err)
			}
			display := member.Display()
			if display == "" {
				display = args[1]
			}
			fmt.Fprintf(a.out(), "added %s to %s\n", display, args[0])
			return nil
		},
	}
}

// findChatMember resolves an email, GitHub login or user id against a member
// list returned by the members endpoint.
func findChatMember(members []api.ChatMember, arg string) (api.ChatMember, bool) {
	byID := project.ValidateUUID(arg) == nil
	for _, m := range members {
		if byID && m.UserID == arg {
			return m, true
		}
		if !byID && (strings.EqualFold(m.Email, arg) || strings.EqualFold(m.GitHubLogin, arg)) {
			return m, true
		}
	}
	return api.ChatMember{}, false
}

func newChatRemoveCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "remove <roomId> <email-or-github-login|userId>",
		Short: "Remove a member from a room you created",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := newChatAPI(cmd)
			if err != nil {
				return failure(err)
			}
			listed, err := a.client.ChatMembers(a.ctx(), args[0])
			if err != nil {
				return failure(err)
			}
			member, ok := findChatMember(listed.Members, args[1])
			if !ok {
				return failure(fmt.Errorf("NOT_FOUND no member %q in room %s", args[1], args[0]))
			}
			if err := a.client.ChatRemoveMember(a.ctx(), args[0], member.UserID); err != nil {
				return failure(err)
			}
			fmt.Fprintf(a.out(), "removed %s from %s\n", member.Display(), args[0])
			return nil
		},
	}
}

func newChatExtendCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "extend <roomId> <duration>",
		Short: "Replace a room's total lifetime from creation (max 60m)",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			// The API takes the new TOTAL lifetime from creation (strictly
			// greater than the current lifetime), not an added increment.
			d, err := time.ParseDuration(args[1])
			if err != nil {
				return failure(fmt.Errorf("invalid duration %q", args[1]))
			}
			seconds, err := chatTTLSeconds(d)
			if err != nil {
				return failure(err)
			}
			a, err := newChatAPI(cmd)
			if err != nil {
				return failure(err)
			}
			room, err := a.client.ChatExtend(a.ctx(), args[0], seconds)
			if err != nil {
				return failure(err)
			}
			fmt.Fprintf(a.out(), "extended room %s\n", room.ID)
			fmt.Fprintf(a.out(), "expires %s\n", formatTimestamp(room.ExpiresAt))
			return nil
		},
	}
}

func newChatCloseCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "close <roomId>",
		Short: "Close a chat room for everyone",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := newChatAPI(cmd)
			if err != nil {
				return failure(err)
			}
			if err := a.client.ChatClose(a.ctx(), args[0]); err != nil {
				return failure(err)
			}
			fmt.Fprintf(a.out(), "closed room %s\n", args[0])
			return nil
		},
	}
}

func newChatJoinCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "join <roomId>",
		Short: "Join a room with the line-oriented terminal chat client",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := newChatAPI(cmd)
			if err != nil {
				return failure(err)
			}
			if err := runChatJoin(cmd, a.client, args[0]); err != nil {
				return failure(chatJoinError(err))
			}
			return nil
		},
	}
}

// chatJoinError maps chat protocol failures to stable exit codes.
func chatJoinError(err error) error {
	switch {
	case errors.Is(err, chats.ErrUnauthorized):
		return WithExitCode(ExitAuth, errors.New("not logged in — run: coon login"))
	case errors.Is(err, chats.ErrForbidden):
		return WithExitCode(ExitForbidden, err)
	default:
		return err
	}
}

// runChatJoin runs the protocol client alongside a stdin line loop. /quit or
// EOF ends the session cleanly. The protocol/state machine lives in
// internal/chats; this function is only terminal IO wiring.
func runChatJoin(cmd *cobra.Command, client *api.Client, roomID string) error {
	ctx, cancel := context.WithCancel(cmd.Context())
	defer cancel()

	out := cmd.OutOrStdout()
	var outMu sync.Mutex
	closed := false
	writeLine := func(format string, args ...any) {
		outMu.Lock()
		defer outMu.Unlock()
		if closed {
			return
		}
		fmt.Fprintf(out, format+"\n", args...)
	}
	onEvent := func(e chats.Event) {
		if line, ok := formatChatEvent(e, roomID); ok {
			writeLine("%s", line)
		}
	}

	chatClient, err := chats.NewClient(chats.Config{
		BaseURL: client.BaseURL,
		Token:   client.Token,
		RoomID:  roomID,
		OnEvent: onEvent,
	})
	if err != nil {
		return err
	}

	runErrCh := make(chan error, 1)
	go func() { runErrCh <- chatClient.Run(ctx) }()

	go func() {
		reader := bufio.NewReader(cmd.InOrStdin())
		for {
			line, readErr := reader.ReadString('\n')
			if len(line) > 0 {
				line = strings.TrimRight(line, "\r\n")
				if line == "/quit" {
					cancel()
					return
				}
				if line != "" {
					if sendErr := chatClient.Send(line); sendErr != nil {
						if ctx.Err() == nil {
							writeLine("%s", chatSendErrorNotice(sendErr))
						}
					}
				}
			}
			if readErr != nil {
				cancel()
				return
			}
		}
	}()

	runErr := <-runErrCh
	outMu.Lock()
	closed = true
	outMu.Unlock()
	cancel()
	return runErr
}

// formatChatEvent renders one protocol event as a human terminal line. It
// reports false for events with no output (acks). No event carries ciphertext
// or keys in its display fields.
func formatChatEvent(e chats.Event, roomID string) (string, bool) {
	switch e.Kind {
	case chats.EventConnected:
		return fmt.Sprintf("joined room %s as %s (expires %s)", roomID, e.Name, formatTimestamp(e.ExpiresAt)), true
	case chats.EventReconnected:
		return fmt.Sprintf("reconnected to room %s as %s; %s", roomID, e.Name, e.Text), true
	case chats.EventPresenceJoin:
		return fmt.Sprintf("* %s joined", e.Name), true
	case chats.EventPresenceKey:
		return fmt.Sprintf("* %s keys announced", e.Name), true
	case chats.EventPresenceLeave:
		return fmt.Sprintf("* %s left (%s)", e.Name, e.Reason), true
	case chats.EventMessage:
		return fmt.Sprintf("%s: %s", e.Name, e.Text), true
	case chats.EventSent:
		return fmt.Sprintf("%s: %s", e.Name, e.Text), true
	case chats.EventAck:
		return "", false
	case chats.EventNotice:
		return fmt.Sprintf("* %s", e.Text), true
	case chats.EventRoomClosed:
		return fmt.Sprintf("* room closed (%s)", e.Reason), true
	case chats.EventError:
		return fmt.Sprintf("* server error %s: %s", e.Code, e.Message), true
	default:
		return "", false
	}
}

// chatSendErrorNotice turns a Send failure into a clear local notice without
// ever including message content.
func chatSendErrorNotice(err error) string {
	switch {
	case errors.Is(err, chats.ErrNoRecipients):
		return "* no other connected members with keys; message not sent"
	case errors.Is(err, chats.ErrNotConnected):
		return "* not connected; message not sent"
	case errors.Is(err, chats.ErrMessageTooLarge):
		return "* message too large (max 8192 bytes); message not sent"
	case errors.Is(err, chats.ErrTooManyRecipients):
		return "* too many recipients (max 7); message not sent"
	default:
		return "* message not sent"
	}
}

// newAdminChatCmd builds `coon admin chat` (admin/owner room listing and
// force-close).
func newAdminChatCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "chat",
		Short: "List and force-close chat rooms (admin/owner)",
	}
	cmd.AddCommand(newAdminChatListCmd(), newAdminChatCloseCmd())
	return cmd
}

func newAdminChatListCmd() *cobra.Command {
	var (
		limit  int
		offset int
		asJSON bool
	)
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List all active chat rooms (metadata only)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			a, err := newAdminAPI(cmd)
			if err != nil {
				return failure(err)
			}
			rooms, err := a.client.AdminChatRooms(a.ctx(), limit, offset)
			if err != nil {
				return failure(err)
			}
			if asJSON {
				return writeJSON(a.out(), rooms)
			}
			rows := [][]string{{"room", "creator", "members", "expires"}}
			for _, r := range rooms.Rooms {
				creator := r.CreatorEmail
				if creator == "" {
					creator = r.CreatorID
				}
				rows = append(rows, []string{
					r.ID, creator, strconv.Itoa(r.MemberCount), formatTimestamp(r.ExpiresAt),
				})
			}
			return writeRows(a.out(), rows)
		},
	}
	cmd.Flags().IntVar(&limit, "limit", 50, "maximum rooms to return (server caps at 100)")
	cmd.Flags().IntVar(&offset, "offset", 0, "pagination offset")
	cmd.Flags().BoolVar(&asJSON, "json", false, jsonFlagUsage)
	return cmd
}

func newAdminChatCloseCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "close <roomId>",
		Short: "Force-close any chat room",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := newAdminAPI(cmd)
			if err != nil {
				return failure(err)
			}
			if err := a.client.ChatClose(a.ctx(), args[0]); err != nil {
				return failure(err)
			}
			fmt.Fprintf(a.out(), "closed room %s\n", args[0])
			return nil
		},
	}
}
