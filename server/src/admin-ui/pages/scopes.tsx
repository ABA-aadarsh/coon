import type { TScopeWithNames } from "../../routes/admin/scopes";
import type { TApp, TProject, TUser } from "../../types";
import { csrfField } from "../csrf";
import { confirmKey, displayUser, Layout, type TFlash } from "../layout";

/**
 * Scopes page (plans/11-admin-ui.md): set (upsert) a user's access to a project
 * and show every existing scope. Without client JS the app checkboxes cannot
 * filter to the selected project, so they are listed per project and the
 * project select picks the one being saved — `setScope` rejects apps that do
 * not belong to it.
 */

export type TScopesProps = {
  readonly scopes: readonly TScopeWithNames[];
  readonly candidates: readonly TUser[];
  readonly projects: readonly TProject[];
  readonly apps: readonly TApp[];
  readonly user: TUser;
  readonly csrf: string;
  readonly flash: TFlash;
  readonly confirm: string | null;
};

export function ScopesPage(props: TScopesProps) {
  const appNames = new Map(props.apps.map((app) => [app.id, app.name]));

  return (
    <Layout title="scopes" user={props.user} csrf={props.csrf} flash={props.flash}>
      <h1>Scopes</h1>

      <h2>set scope</h2>
      {props.candidates.length === 0 || props.projects.length === 0 ? (
        <p class="muted">a scope needs a claimed user and a project — create both first.</p>
      ) : (
        <form method="post" action="/admin/scopes/set">
          {csrfField(props.csrf)}
          <p>
            <label>
              user{" "}
              <select name="userId" required>
                {props.candidates.map((candidate) => (
                  <option value={candidate.id} key={candidate.id}>
                    {displayUser(candidate)}
                  </option>
                ))}
              </select>
            </label>
            <label>
              project{" "}
              <select name="projectId" required>
                {props.projects.map((project) => (
                  <option value={project.id} key={project.id}>
                    {project.name}
                  </option>
                ))}
              </select>
            </label>
          </p>
          {props.projects.map((project) => {
            const projectApps = props.apps.filter((app) => app.projectId === project.id);
            return (
              <fieldset key={project.id}>
                <legend>{`${project.name} — apps`}</legend>
                {projectApps.length === 0 ? (
                  <span class="muted">no apps yet</span>
                ) : (
                  projectApps.map((app) => (
                    <label key={app.id}>
                      <input type="checkbox" name="appIds" value={app.id} /> {app.name}
                    </label>
                  ))
                )}
              </fieldset>
            );
          })}
          <p class="muted">none selected = the whole project, including apps created later.</p>
          <p>
            <label>
              <input type="checkbox" name="canRead" value="on" /> read
            </label>
            <label>
              <input type="checkbox" name="canWrite" value="on" /> write
            </label>
            <button type="submit">save scope</button>
          </p>
        </form>
      )}

      <h2>existing scopes</h2>
      <table>
        <thead>
          <tr>
            <th>user</th>
            <th>project</th>
            <th>read</th>
            <th>write</th>
            <th>apps</th>
            <th>actions</th>
          </tr>
        </thead>
        <tbody>
          {props.scopes.length === 0 ? (
            <tr>
              <td colspan={6} class="muted">
                no scopes
              </td>
            </tr>
          ) : (
            props.scopes.map((scope) => (
              <tr key={scope.id}>
                <td>{displayUser({ email: scope.userEmail, githubLogin: scope.userLogin })}</td>
                <td>{scope.projectName}</td>
                <td>{scope.canRead ? "yes" : "no"}</td>
                <td>{scope.canWrite ? "yes" : "no"}</td>
                <td>
                  {scope.appIds.length === 0
                    ? "whole project"
                    : scope.appIds.map((appId) => appNames.get(appId) ?? appId).join(", ")}
                </td>
                <td>
                  {props.confirm === confirmKey("scope", scope.id) ? (
                    <>
                      <form
                        class="inline"
                        method="post"
                        action={`/admin/scopes/${encodeURIComponent(scope.id)}/delete`}
                      >
                        {csrfField(props.csrf)}
                        <button type="submit" class="danger">
                          yes, remove scope
                        </button>
                      </form>{" "}
                      <a href="/admin/scopes">cancel</a>
                    </>
                  ) : (
                    <a
                      class="danger"
                      href={`/admin/scopes?confirm=${encodeURIComponent(confirmKey("scope", scope.id))}`}
                    >
                      remove?
                    </a>
                  )}
                </td>
              </tr>
            ))
          )}
        </tbody>
      </table>
    </Layout>
  );
}
