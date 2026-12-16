import type { TUser } from "../../types";
import { csrfField } from "../csrf";
import { confirmKey, displayUser, formatTime, Layout, type TFlash } from "../layout";

/**
 * Admins page (plans/11-admin-ui.md): the owner row (immutable), the admin list
 * with two-step demote, and a promote form over claimed `user` rows.
 */

export type TAdminsProps = {
  readonly admins: readonly TUser[];
  readonly claimable: readonly TUser[];
  readonly user: TUser;
  readonly csrf: string;
  readonly flash: TFlash;
  readonly confirm: string | null;
};

export function AdminsPage(props: TAdminsProps) {
  return (
    <Layout title="admins" user={props.user} csrf={props.csrf} flash={props.flash}>
      <h1>Admins</h1>
      <p class="muted">admins get every admin capability except admin management and this UI.</p>

      <table>
        <thead>
          <tr>
            <th>email</th>
            <th>role</th>
            <th>name</th>
            <th>since</th>
            <th>actions</th>
          </tr>
        </thead>
        <tbody>
          {props.admins.map((admin) => (
            <tr key={admin.id}>
              <td>{displayUser(admin)}</td>
              <td>{admin.role === "owner" ? <span class="badge">owner</span> : "admin"}</td>
              <td>{admin.name ?? <span class="muted">—</span>}</td>
              <td>{formatTime(admin.createdAt)}</td>
              <td>
                {admin.role === "owner" ? (
                  <span class="muted">owner (immutable)</span>
                ) : props.confirm === confirmKey("admin", admin.id) ? (
                  <>
                    <form
                      class="inline"
                      method="post"
                      action={`/admin/admins/${encodeURIComponent(admin.id)}/remove`}
                    >
                      {csrfField(props.csrf)}
                      <button type="submit" class="danger">
                        yes, demote
                      </button>
                    </form>{" "}
                    <a href="/admin/admins">cancel</a>
                  </>
                ) : (
                  <a
                    class="danger"
                    href={`/admin/admins?confirm=${encodeURIComponent(confirmKey("admin", admin.id))}`}
                  >
                    demote?
                  </a>
                )}
              </td>
            </tr>
          ))}
        </tbody>
      </table>

      <h2>promote admin</h2>
      {props.claimable.length === 0 ? (
        <p class="muted">
          no claimed users without a role to promote — create a slot and let it log in first.
        </p>
      ) : (
        <form method="post" action="/admin/admins/create">
          {csrfField(props.csrf)}
          <label>
            user{" "}
            <select name="userId" required>
              {props.claimable.map((candidate) => (
                <option value={candidate.id} key={candidate.id}>
                  {displayUser(candidate)}
                </option>
              ))}
            </select>
          </label>
          <button type="submit">promote</button>
        </form>
      )}
    </Layout>
  );
}
