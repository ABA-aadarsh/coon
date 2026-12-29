import type { TUser } from "../../types";
import { displayUser, Layout, type TFlash } from "../layout";

/**
 * Dashboard (plans/11-admin-ui.md): server identity, owner email and four cheap
 * `COUNT(*)` figures. No env values, no project content — just sizing. Both the
 * name and the owner email come from the database (`server_meta`, `users`), fixed
 * at first boot — never from the live env (plans/02-data-model.md, plans/16).
 */

export type TDashboardCounts = {
  readonly users: number;
  readonly projects: number;
  readonly environments: number;
  readonly sessions: number;
};

export type TDashboardProps = {
  readonly serverName: string;
  readonly ownerEmail: string;
  readonly user: TUser;
  readonly csrf: string;
  readonly flash: TFlash;
  readonly counts: TDashboardCounts;
};

const COUNT_ROWS: ReadonlyArray<{
  readonly label: string;
  readonly key: keyof TDashboardCounts;
}> = [
  { label: "users", key: "users" },
  { label: "projects", key: "projects" },
  { label: "environments", key: "environments" },
  { label: "sessions", key: "sessions" },
];

export function DashboardPage(props: TDashboardProps) {
  return (
    <Layout title="dashboard" user={props.user} csrf={props.csrf} flash={props.flash}>
      <h1>{props.serverName}</h1>
      <p>
        owner: <code>{props.ownerEmail}</code>
      </p>
      <table>
        <thead>
          <tr>
            <th>what</th>
            <th>count</th>
          </tr>
        </thead>
        <tbody>
          {COUNT_ROWS.map((row) => (
            <tr key={row.key}>
              <td>{row.label}</td>
              <td>{props.counts[row.key]}</td>
            </tr>
          ))}
        </tbody>
      </table>
      <p class="muted">
        logged in as {displayUser(props.user)}. env values are CLI-only: <code>coon sync</code> /{" "}
        <code>coon push</code>. ephemeral chat rooms: <a href="/admin/chat">/admin/chat</a>.
      </p>
    </Layout>
  );
}
