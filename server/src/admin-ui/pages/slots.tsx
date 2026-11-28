import type { TSlot } from "../../routes/admin/slots";
import type { TUser } from "../../types";
import { csrfField } from "../csrf";
import { confirmKey, formatTime, Layout, type TFlash } from "../layout";

/**
 * Slots page (plans/11-admin-ui.md): the users table, an unclaimed-by-default
 * create form, and JS-free two-step delete/reset. The owner row is listed but
 * carries no actions (owner is immutable).
 */

export type TSlotsProps = {
  readonly slots: readonly TSlot[];
  readonly user: TUser;
  readonly csrf: string;
  readonly flash: TFlash;
  readonly confirm: string | null;
};

export function SlotsPage(props: TSlotsProps) {
  return (
    <Layout title="slots" user={props.user} csrf={props.csrf} flash={props.flash}>
      <h1>Slots</h1>
      <p class="muted">
        a slot exists before first login; it binds the Google account on the first successful login.
      </p>

      <table>
        <thead>
          <tr>
            <th>email</th>
            <th>claimed</th>
            <th>name</th>
            <th>role</th>
            <th>created</th>
            <th>actions</th>
          </tr>
        </thead>
        <tbody>
          {props.slots.map((slot) => (
            <tr key={slot.id}>
              <td>{slot.email}</td>
              <td>
                {slot.claimed ? <span class="badge">claimed</span> : <span class="muted">no</span>}
              </td>
              <td>{slot.name ?? <span class="muted">—</span>}</td>
              <td>{slot.role}</td>
              <td>{formatTime(slot.createdAt)}</td>
              <td>
                <SlotActions
                  slot={slot}
                  csrf={props.csrf}
                  confirming={props.confirm === confirmKey("slot", slot.id)}
                />
              </td>
            </tr>
          ))}
        </tbody>
      </table>

      <h2>create slot</h2>
      <form method="post" action="/admin/slots/create">
        {csrfField(props.csrf)}
        <label>
          email <input type="email" name="email" required size={32} />
        </label>
        <label>
          name (optional) <input type="text" name="name" maxlength={128} size={20} />
        </label>
        <button type="submit">create</button>
      </form>
    </Layout>
  );
}

function SlotActions(props: {
  readonly slot: TSlot;
  readonly csrf: string;
  readonly confirming: boolean;
}) {
  if (props.slot.role === "owner") {
    return <span class="muted">owner (immutable)</span>;
  }

  if (!props.confirming) {
    const key = confirmKey("slot", props.slot.id);
    return (
      <>
        <a class="danger" href={`/admin/slots?confirm=${encodeURIComponent(key)}`}>
          delete?
        </a>{" "}
        · <a href={`/admin/slots?confirm=${encodeURIComponent(key)}`}>reset?</a>
      </>
    );
  }

  return (
    <>
      <form
        class="inline"
        method="post"
        action={`/admin/slots/${encodeURIComponent(props.slot.id)}/delete`}
      >
        {csrfField(props.csrf)}
        <button type="submit" class="danger">
          yes, delete
        </button>
      </form>{" "}
      <form
        class="inline"
        method="post"
        action={`/admin/slots/${encodeURIComponent(props.slot.id)}/reset`}
      >
        {csrfField(props.csrf)}
        <button type="submit">yes, reset</button>
      </form>{" "}
      <a href="/admin/slots">cancel</a>
    </>
  );
}
