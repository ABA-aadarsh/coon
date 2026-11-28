import type { TApp, TEnvironment, TProject, TUser } from "../../types";
import { csrfField } from "../csrf";
import { confirmKey, formatTime, Layout, type TFlash } from "../layout";

/**
 * Projects page (plans/11-admin-ui.md): one section per project with its apps
 * and environments, create forms, and two-step deletes. Names, ids and file
 * types only — the UI has no env-value viewer, ever.
 */

/** One project plus the children the page renders underneath it. */
export type TProjectView = {
  readonly project: TProject;
  readonly apps: readonly TApp[];
  readonly environments: readonly TEnvironment[];
};

export type TProjectsProps = {
  readonly projects: readonly TProjectView[];
  readonly user: TUser;
  readonly csrf: string;
  readonly flash: TFlash;
  readonly confirm: string | null;
};

export function ProjectsPage(props: TProjectsProps) {
  return (
    <Layout title="projects" user={props.user} csrf={props.csrf} flash={props.flash}>
      <h1>Projects</h1>

      {props.projects.length === 0 ? (
        <p class="muted">no projects yet — create the first one below.</p>
      ) : (
        props.projects.map((view) => (
          <ProjectSection
            key={view.project.id}
            view={view}
            csrf={props.csrf}
            confirm={props.confirm}
          />
        ))
      )}

      <h2>create project</h2>
      <form method="post" action="/admin/projects/create">
        {csrfField(props.csrf)}
        <label>
          name <input type="text" name="name" required maxlength={64} size={24} />
        </label>
        <button type="submit">create</button>
      </form>
    </Layout>
  );
}

function ProjectSection(props: {
  readonly view: TProjectView;
  readonly csrf: string;
  readonly confirm: string | null;
}) {
  const project = props.view.project;

  return (
    <section>
      <h2>
        {project.name} <span class="muted">id {project.id}</span>
      </h2>
      <p class="muted">created {formatTime(project.createdAt)}</p>
      <p>
        {props.confirm === confirmKey("project", project.id) ? (
          <>
            <span class="danger">delete this project with all apps, environments and scopes?</span>{" "}
            <form
              class="inline"
              method="post"
              action={`/admin/projects/${encodeURIComponent(project.id)}/delete`}
            >
              {csrfField(props.csrf)}
              <button type="submit" class="danger">
                yes, delete project
              </button>
            </form>{" "}
            <a href="/admin/projects">cancel</a>
          </>
        ) : (
          <a
            class="danger"
            href={`/admin/projects?confirm=${encodeURIComponent(confirmKey("project", project.id))}`}
          >
            delete project?
          </a>
        )}
      </p>

      <h3 class="muted">apps</h3>
      <table>
        <thead>
          <tr>
            <th>app</th>
            <th>id</th>
            <th>created</th>
            <th>actions</th>
          </tr>
        </thead>
        <tbody>
          {props.view.apps.length === 0 ? (
            <tr>
              <td colspan={4} class="muted">
                no apps
              </td>
            </tr>
          ) : (
            props.view.apps.map((app) => (
              <tr key={app.id}>
                <td>{app.name}</td>
                <td>
                  <code>{app.id}</code>
                </td>
                <td>{formatTime(app.createdAt)}</td>
                <td>
                  {props.confirm === confirmKey("app", app.id) ? (
                    <>
                      <form
                        class="inline"
                        method="post"
                        action={`/admin/projects/${encodeURIComponent(project.id)}/apps/${encodeURIComponent(app.id)}/delete`}
                      >
                        {csrfField(props.csrf)}
                        <button type="submit" class="danger">
                          yes, delete app
                        </button>
                      </form>{" "}
                      <a href="/admin/projects">cancel</a>
                    </>
                  ) : (
                    <a
                      class="danger"
                      href={`/admin/projects?confirm=${encodeURIComponent(confirmKey("app", app.id))}`}
                    >
                      delete?
                    </a>
                  )}
                </td>
              </tr>
            ))
          )}
        </tbody>
      </table>
      <form method="post" action={`/admin/projects/${encodeURIComponent(project.id)}/apps/create`}>
        {csrfField(props.csrf)}
        <label>
          new app <input type="text" name="name" required maxlength={64} size={18} />
        </label>
        <button type="submit">create app</button>
      </form>

      <h3 class="muted">environments</h3>
      <table>
        <thead>
          <tr>
            <th>environment</th>
            <th>file type</th>
            <th>created</th>
            <th>actions</th>
          </tr>
        </thead>
        <tbody>
          {props.view.environments.length === 0 ? (
            <tr>
              <td colspan={4} class="muted">
                no environments
              </td>
            </tr>
          ) : (
            props.view.environments.map((environment) => (
              <tr key={environment.id}>
                <td>{environment.name}</td>
                <td>
                  <code>{environment.fileType}</code>
                </td>
                <td>{formatTime(environment.createdAt)}</td>
                <td>
                  {props.confirm === confirmKey("env", environment.id) ? (
                    <>
                      <form
                        class="inline"
                        method="post"
                        action={`/admin/projects/${encodeURIComponent(project.id)}/envs/${encodeURIComponent(environment.id)}/delete`}
                      >
                        {csrfField(props.csrf)}
                        <button type="submit" class="danger">
                          yes, delete environment
                        </button>
                      </form>{" "}
                      <a href="/admin/projects">cancel</a>
                    </>
                  ) : (
                    <a
                      class="danger"
                      href={`/admin/projects?confirm=${encodeURIComponent(confirmKey("env", environment.id))}`}
                    >
                      delete?
                    </a>
                  )}
                </td>
              </tr>
            ))
          )}
        </tbody>
      </table>
      <form method="post" action={`/admin/projects/${encodeURIComponent(project.id)}/envs/create`}>
        {csrfField(props.csrf)}
        <label>
          new environment <input type="text" name="name" required maxlength={32} size={18} />
        </label>
        <label>
          file type{" "}
          <select name="fileType" required>
            <option value=".env">.env</option>
            <option value=".dev.vars">.dev.vars</option>
          </select>
        </label>
        <button type="submit">create environment</button>
      </form>
    </section>
  );
}
