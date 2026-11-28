import type { TAuditEvent } from "../../lib/audit";
import type { TProject, TUser } from "../../types";
import { formatTime, Layout, type TFlash } from "../layout";

/**
 * Audit page (plans/11-admin-ui.md, plans/06-audit.md): newest first, 50 per
 * page, filters for since-date and project. Metadata is rendered as its JSON
 * text — the audit contract never stores env keys or values, and this page adds
 * no lookups that could surface them.
 */

export type TAuditFilters = {
  /** `YYYY-MM-DD` from the date input; empty means unfiltered. */
  readonly since: string;
  readonly projectId: string;
  readonly offset: number;
};

export type TAuditProps = {
  readonly events: readonly TAuditEvent[];
  readonly nextOffset: number | null;
  readonly projects: readonly TProject[];
  readonly filters: TAuditFilters;
  readonly user: TUser;
  readonly csrf: string;
  readonly flash: TFlash;
};

export function AuditPage(props: TAuditProps) {
  const projectNames = new Map(props.projects.map((project) => [project.id, project.name]));

  return (
    <Layout title="audit" user={props.user} csrf={props.csrf} flash={props.flash}>
      <h1>Audit</h1>

      <form method="get" action="/admin/audit">
        <label>
          since <input type="date" name="since" value={props.filters.since} />
        </label>
        <label>
          project{" "}
          <select name="projectId">
            <option value="">all</option>
            {props.projects.map((project) => (
              <option
                value={project.id}
                key={project.id}
                selected={project.id === props.filters.projectId}
              >
                {project.name}
              </option>
            ))}
          </select>
        </label>
        <button type="submit">filter</button>
      </form>

      <table>
        <thead>
          <tr>
            <th>time</th>
            <th>actor</th>
            <th>action</th>
            <th>project</th>
            <th>meta</th>
          </tr>
        </thead>
        <tbody>
          {props.events.length === 0 ? (
            <tr>
              <td colspan={5} class="muted">
                no events
              </td>
            </tr>
          ) : (
            props.events.map((event) => (
              <tr key={event.id}>
                <td>{formatTime(event.at)}</td>
                <td>{event.actorEmail ?? <span class="muted">deleted user</span>}</td>
                <td>
                  <code>{event.action}</code>
                </td>
                <td>
                  {event.projectId === null
                    ? "—"
                    : (projectNames.get(event.projectId) ?? <code>{event.projectId}</code>)}
                </td>
                <td>
                  <pre>{event.meta === null ? "—" : JSON.stringify(event.meta)}</pre>
                </td>
              </tr>
            ))
          )}
        </tbody>
      </table>

      {props.nextOffset === null ? null : (
        <p>
          <a href={nextPageUrl(props.filters, props.nextOffset)}>next page</a>
        </p>
      )}
    </Layout>
  );
}

/** Carries the active filters into the next page; `offset` is the only cursor. */
function nextPageUrl(filters: TAuditFilters, offset: number): string {
  const params = new URLSearchParams();
  if (filters.since !== "") {
    params.set("since", filters.since);
  }
  if (filters.projectId !== "") {
    params.set("projectId", filters.projectId);
  }
  params.set("offset", String(offset));
  return `/admin/audit?${params.toString()}`;
}
