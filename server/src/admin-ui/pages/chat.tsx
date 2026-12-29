import type { TAdminChatRoom } from "../../routes/admin/chat";
import type { TUser } from "../../types";
import { csrfField } from "../csrf";
import { confirmKey, formatTime, Layout, type TFlash } from "../layout";

/**
 * Owner chat rooms page (plans/sprint-2 contract): active rooms with metadata
 * only and a JS-free two-step close confirm. No message content exists to show
 * and none is ever fetched here.
 */

export type TChatRoomsPageProps = {
  readonly rooms: readonly TAdminChatRoom[];
  readonly user: TUser;
  readonly csrf: string;
  readonly flash: TFlash;
  readonly confirm: string | null;
};

export function ChatRoomsPage(props: TChatRoomsPageProps) {
  return (
    <Layout title="chat" user={props.user} csrf={props.csrf} flash={props.flash}>
      <h1>Chat rooms</h1>
      <p class="muted">
        active ephemeral chat rooms. messages are never stored; this page shows room metadata only
        and closing a room ends it for every member.
      </p>

      <table>
        <thead>
          <tr>
            <th>room</th>
            <th>creator</th>
            <th>created</th>
            <th>expires</th>
            <th>members</th>
            <th>actions</th>
          </tr>
        </thead>
        <tbody>
          {props.rooms.map((room) => (
            <tr key={room.id}>
              <td>
                <code>{room.id}</code>
              </td>
              <td>{room.creatorEmail ?? <span class="muted">{room.creatorId}</span>}</td>
              <td>{formatTime(room.createdAt)}</td>
              <td>{formatTime(room.expiresAt)}</td>
              <td>{room.memberCount}</td>
              <td>
                <RoomActions
                  room={room}
                  csrf={props.csrf}
                  confirming={props.confirm === confirmKey("room", room.id)}
                />
              </td>
            </tr>
          ))}
        </tbody>
      </table>
      {props.rooms.length === 0 ? <p class="muted">no active chat rooms.</p> : null}
    </Layout>
  );
}

function RoomActions(props: {
  readonly room: TAdminChatRoom;
  readonly csrf: string;
  readonly confirming: boolean;
}) {
  if (!props.confirming) {
    const key = confirmKey("room", props.room.id);
    return (
      <a class="danger" href={`/admin/chat?confirm=${encodeURIComponent(key)}`}>
        close?
      </a>
    );
  }

  return (
    <>
      <form
        class="inline"
        method="post"
        action={`/admin/chat/${encodeURIComponent(props.room.id)}/close`}
      >
        {csrfField(props.csrf)}
        <button type="submit" class="danger">
          yes, close room
        </button>
      </form>{" "}
      <a href="/admin/chat">cancel</a>
    </>
  );
}
