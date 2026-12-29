import { and, asc, count, eq, isNotNull } from "drizzle-orm";
import { type Context, Hono, type MiddlewareHandler } from "hono";
import { deleteCookie } from "hono/cookie";
import type { HtmlEscapedString } from "hono/utils/html";
import { getClient, type TDb } from "../db/client";
import { apps, environments, projects, serverMeta, sessions, users } from "../db/schema";
import { getEnv } from "../env";
import { writeAudit } from "../lib/audit";
import { hashToken } from "../lib/crypto";
import type { TErrorEnvelope } from "../lib/errors";
import { authMiddleware, type HonoAppEnv } from "../middleware/auth";
import { createAdmin, demoteAdmin, listAdmins, ZAdminCreate } from "../routes/admin/admins";
import { auditContext, listEvents, type TAuditQuery, ZAuditQuery } from "../routes/admin/audit";
import { listAdminChatRooms } from "../routes/admin/chat";
import {
  createApp,
  createEnvironment,
  createProject,
  deleteApp,
  deleteEnvironment,
  deleteProject,
  listProjects,
  ZAppCreate,
  ZEnvironmentCreate,
  ZProjectCreate,
} from "../routes/admin/projects";
import { deleteScope, listScopes, setScope, ZScopeSet } from "../routes/admin/scopes";
import { createSlot, deleteSlot, listSlots, resetSlot, ZSlotCreate } from "../routes/admin/slots";
import { closeChatRoom } from "../routes/chat";
import { startWebChallenge } from "../routes/oauth";
import type { TUser } from "../types";
import { csrfTokenFor, SESSION_COOKIE, sessionToken, verifyRequestCsrf } from "./csrf";
import { readFlash, StatusPage } from "./layout";
import { AdminsPage } from "./pages/admins";
import { AuditPage, type TAuditFilters } from "./pages/audit";
import { ChatRoomsPage } from "./pages/chat";
import { DashboardPage, type TDashboardCounts } from "./pages/dashboard";
import { LoginPage } from "./pages/login";
import { ProjectsPage, type TProjectView } from "./pages/projects";
import { ScopesPage } from "./pages/scopes";
import { SlotsPage } from "./pages/slots";

/**
 * Owner web UI routes (plans/11-admin-ui.md): server-rendered pages plus the
 * form-action endpoints that call the exact same core handlers the JSON API
 * uses. Only the input parsing (form vs JSON) and the response (302 + flash vs
 * JSON) differ, so UI actions are audited identically to API actions.
 *
 * Auth is cookie-first through the shared `authMiddleware`; a missing or dead
 * session redirects to `/admin/login` (the UI never shows a JSON 401), and a
 * non-owner gets the same 403 page a stranger sees.
 */

/** No scripts at all; the single inline stylesheet is allowed (plans/11-admin-ui.md). */
const CSP = "default-src 'self'; style-src 'unsafe-inline'";

/** Rendered page ceiling for one audit view; the API's own default is the same. */
const AUDIT_PAGE_LIMIT = 50;

/** Result shape every admin core function returns: success or an error envelope. */
type TActionResult = { readonly ok: true } | { readonly ok: false; readonly error: TErrorEnvelope };

/** Dashboard identity as recorded in the database at first boot. */
type TServerIdentity = {
  readonly serverName: string;
  readonly ownerEmail: string;
};

// ---------------------------------------------------------------------------
// Response + request plumbing
// ---------------------------------------------------------------------------

/** Every HTML response carries the no-script CSP. */
function htmlResponse(
  c: Context<HonoAppEnv>,
  markup: HtmlEscapedString | Promise<HtmlEscapedString>,
  status: 200 | 403 = 200,
): Response | Promise<Response> {
  c.header("Content-Security-Policy", CSP);
  return c.html(markup, status);
}

/**
 * Owner gate: authenticate with the shared middleware, redirect to the login
 * page when the session is unusable, and answer non-owners with the 403 page
 * (plans/11-admin-ui.md: admins and users get the same page).
 */
function ownerGuard(): MiddlewareHandler<HonoAppEnv> {
  const authenticate = authMiddleware();
  return async (c, next) => {
    let authenticated = false;
    await authenticate(c, async () => {
      authenticated = true;
    });

    if (!authenticated) {
      return c.redirect("/admin/login", 302);
    }

    const user = c.get("user");
    if (user.role !== "owner") {
      return htmlResponse(c, <StatusPage title="403 FORBIDDEN" message="owner only" />, 403);
    }

    await next();
  };
}

/** 302 back to a page with the flash query params (plans/11-admin-ui.md). */
function back(
  c: Context<HonoAppEnv>,
  page: string,
  flash: { readonly ok?: string; readonly error?: string },
): Response {
  const params = new URLSearchParams();
  if (flash.ok !== undefined) {
    params.set("ok", flash.ok);
  }
  if (flash.error !== undefined) {
    params.set("error", flash.error);
  }
  const query = params.toString();
  return c.redirect(query === "" ? page : `${page}?${query}`, 302);
}

/** A rejected form token: same 403 page shape, one fixed sentence. */
function csrfForbidden(c: Context<HonoAppEnv>): Response | Promise<Response> {
  return htmlResponse(
    c,
    <StatusPage title="403 FORBIDDEN" message="invalid or missing csrf token" />,
    403,
  );
}

/** Maps a core-handler result onto the flash redirect for its page. */
function finish(c: Context<HonoAppEnv>, page: string, ok: string, result: TActionResult): Response {
  if (!result.ok) {
    return back(c, page, { error: result.error.error.code });
  }
  return back(c, page, { ok });
}

/** Form body reader: single values, repeated values (checkboxes) and presence. */
type TForm = {
  readonly one: (key: string) => string | undefined;
  readonly many: (key: string) => readonly string[];
  readonly checked: (key: string) => boolean;
};

async function readForm(c: Context<HonoAppEnv>): Promise<TForm> {
  // Cached by Hono: the CSRF guard above already parsed the same body.
  const body = await c.req.parseBody({ all: true });

  const values = (key: string): readonly string[] => {
    const value = body[key];
    if (typeof value === "string") {
      return value === "" ? [] : [value];
    }
    if (Array.isArray(value)) {
      return value.filter((item): item is string => typeof item === "string" && item !== "");
    }
    return [];
  };

  return {
    one: (key) => values(key)[0],
    many: values,
    checked: (key) => body[key] !== undefined,
  };
}

/** Optional audit columns, omitted entirely when the header is absent. */
function requestMeta(c: Context<HonoAppEnv>): {
  readonly ip?: string;
  readonly userAgent?: string;
} {
  const meta: { ip?: string; userAgent?: string } = {};
  const ip = c.req.header("cf-connecting-ip");
  const userAgent = c.req.header("user-agent");
  if (ip !== undefined) {
    meta.ip = ip;
  }
  if (userAgent !== undefined) {
    meta.userAgent = userAgent;
  }
  return meta;
}

// ---------------------------------------------------------------------------
// Data loaders (same drizzle client as the API; read-only selects)
// ---------------------------------------------------------------------------

/** Four `COUNT(*)` queries — the dashboard's whole data load (plans/11-admin-ui.md). */
async function loadCounts(db: TDb): Promise<TDashboardCounts> {
  const [userRow, projectRow, environmentRow, sessionRow] = await Promise.all([
    db.select({ n: count() }).from(users),
    db.select({ n: count() }).from(projects),
    db.select({ n: count() }).from(environments),
    db.select({ n: count() }).from(sessions),
  ]);

  return {
    users: userRow[0]?.n ?? 0,
    projects: projectRow[0]?.n ?? 0,
    environments: environmentRow[0]?.n ?? 0,
    sessions: sessionRow[0]?.n ?? 0,
  };
}

/** Claimed `user` rows — the only promotable / scopable targets. */
async function loadCandidates(db: TDb): Promise<readonly TUser[]> {
  return await db
    .select({
      id: users.id,
      email: users.email,
      githubLogin: users.githubLogin,
      name: users.name,
      role: users.role,
      createdAt: users.createdAt,
      updatedAt: users.updatedAt,
    })
    .from(users)
    .where(and(eq(users.role, "user"), isNotNull(users.githubId)))
    .orderBy(asc(users.email));
}

/**
 * Server name and owner email as stored at first boot: `server_meta` row `1`
 * (plans/02-data-model.md Bootstrap #2) and the immutable `role = "owner"` row.
 * Live env changes after boot must not rename the server or move ownership
 * (plans/16-release.md); the env values only cover a row-less database.
 */
async function loadServerIdentity(db: TDb, fallback: TServerIdentity): Promise<TServerIdentity> {
  const [[meta], [owner]] = await Promise.all([
    db
      .select({ serverName: serverMeta.serverName })
      .from(serverMeta)
      .where(eq(serverMeta.id, 1))
      .limit(1),
    db.select({ email: users.email }).from(users).where(eq(users.role, "owner")).limit(1),
  ]);

  return {
    serverName: meta?.serverName ?? fallback.serverName,
    ownerEmail: owner?.email ?? fallback.ownerEmail,
  };
}

/** Projects with their apps and environments, for the projects page. */
async function loadProjects(db: TDb): Promise<readonly TProjectView[]> {
  const projectRows = await listProjects(db);
  const appRows = await db
    .select({
      id: apps.id,
      projectId: apps.projectId,
      name: apps.name,
      createdAt: apps.createdAt,
      updatedAt: apps.updatedAt,
    })
    .from(apps)
    .orderBy(asc(apps.projectId), asc(apps.name));
  const environmentRows = await db
    .select({
      id: environments.id,
      projectId: environments.projectId,
      name: environments.name,
      fileType: environments.fileType,
      createdAt: environments.createdAt,
      updatedAt: environments.updatedAt,
    })
    .from(environments)
    .orderBy(asc(environments.projectId), asc(environments.name));

  return projectRows.map((project) => ({
    project,
    apps: appRows.filter((app) => app.projectId === project.id),
    environments: environmentRows.filter((row) => row.projectId === project.id),
  }));
}

/** All apps, grouped by project on the page — the scope form's checkbox source. */
async function loadApps(db: TDb): Promise<
  readonly {
    readonly id: string;
    readonly projectId: string;
    readonly name: string;
    readonly createdAt: number;
    readonly updatedAt: number;
  }[]
> {
  return await db
    .select({
      id: apps.id,
      projectId: apps.projectId,
      name: apps.name,
      createdAt: apps.createdAt,
      updatedAt: apps.updatedAt,
    })
    .from(apps)
    .orderBy(asc(apps.projectId), asc(apps.name));
}

/**
 * Audit filters from the query string: `since` is a date input (`YYYY-MM-DD`,
 * UTC midnight), `projectId` a project select, `offset` the page cursor. A
 * malformed value degrades to "no filter" instead of a 422 page.
 */
function readAuditFilters(c: Context<HonoAppEnv>): {
  readonly filters: TAuditFilters;
  readonly query: TAuditQuery;
} {
  const since = c.req.query("since") ?? "";
  const projectId = c.req.query("projectId") ?? "";
  const offsetRaw = c.req.query("offset") ?? "";
  const filters: TAuditFilters = { since, projectId, offset: 0 };

  const parsedSince = /^\d{4}-\d{2}-\d{2}$/.test(since)
    ? Date.parse(`${since}T00:00:00.000Z`)
    : Number.NaN;
  const parsed = ZAuditQuery.safeParse({
    since: Number.isNaN(parsedSince) ? undefined : parsedSince,
    projectId,
    offset: offsetRaw === "" ? undefined : offsetRaw,
    limit: AUDIT_PAGE_LIMIT,
  });

  if (!parsed.success) {
    return { filters, query: { limit: AUDIT_PAGE_LIMIT } };
  }

  return {
    filters: { ...filters, offset: parsed.data.offset ?? 0 },
    query: parsed.data,
  };
}

/** Flash state for a page render, read off the request URL. */
function flashOf(c: Context<HonoAppEnv>) {
  return readFlash(c.req.url);
}

/**
 * Per-session CSRF token for rendering forms on a page. The owner guard ran
 * first, so a session cookie exists; without one the token is empty and every
 * form on the page will be rejected (fail closed).
 */
async function csrfTokenForUser(c: Context<HonoAppEnv>): Promise<string> {
  const token = sessionToken(c);
  return token === null ? "" : await csrfTokenFor(token);
}

// ---------------------------------------------------------------------------
// Router
// ---------------------------------------------------------------------------

export function adminUiRouter(): Hono<HonoAppEnv> {
  const router = new Hono<HonoAppEnv>();

  // -- login ---------------------------------------------------------------

  router.get("/admin/login", async (c) => {
    const error = c.req.query("error");
    if (error !== undefined && error !== "") {
      return htmlResponse(c, <LoginPage error={error} />);
    }

    const env = getEnv(c);
    const origin = new URL(c.req.url).origin;
    const redirectUri = `${origin}/api/v1/oauth/web/callback`;
    const challenge = await startWebChallenge(getClient(c.env.DB), redirectUri);
    const authorize = new URL("https://github.com/login/oauth/authorize");
    authorize.searchParams.set("client_id", env.COON_GITHUB_CLIENT_ID);
    authorize.searchParams.set("redirect_uri", redirectUri);
    authorize.searchParams.set("scope", "read:user user:email");
    authorize.searchParams.set("state", challenge.state);
    authorize.searchParams.set("code_challenge", challenge.codeChallenge);
    authorize.searchParams.set("code_challenge_method", "S256");

    return c.redirect(authorize.toString(), 302);
  });

  // -- pages ---------------------------------------------------------------

  router.get("/admin", ownerGuard(), async (c) => {
    const env = getEnv(c);
    const db = getClient(c.env.DB);
    const [counts, identity] = await Promise.all([
      loadCounts(db),
      loadServerIdentity(db, {
        serverName: env.COON_SERVER_NAME,
        ownerEmail: env.COON_OWNER_EMAIL,
      }),
    ]);
    const user = c.get("user");
    const csrf = await csrfTokenForUser(c);

    return htmlResponse(
      c,
      <DashboardPage
        serverName={identity.serverName}
        ownerEmail={identity.ownerEmail}
        user={user}
        csrf={csrf}
        flash={flashOf(c)}
        counts={counts}
      />,
    );
  });

  router.get("/admin/slots", ownerGuard(), async (c) => {
    const db = getClient(c.env.DB);
    const slots = await listSlots(db);
    const user = c.get("user");
    const csrf = await csrfTokenForUser(c);

    return htmlResponse(
      c,
      <SlotsPage
        slots={slots}
        user={user}
        csrf={csrf}
        flash={flashOf(c)}
        confirm={c.req.query("confirm") ?? null}
      />,
    );
  });

  router.get("/admin/admins", ownerGuard(), async (c) => {
    const db = getClient(c.env.DB);
    const [admins, candidates] = await Promise.all([listAdmins(db), loadCandidates(db)]);
    const user = c.get("user");
    const csrf = await csrfTokenForUser(c);

    return htmlResponse(
      c,
      <AdminsPage
        admins={admins}
        claimable={candidates}
        user={user}
        csrf={csrf}
        flash={flashOf(c)}
        confirm={c.req.query("confirm") ?? null}
      />,
    );
  });

  router.get("/admin/projects", ownerGuard(), async (c) => {
    const db = getClient(c.env.DB);
    const projectViews = await loadProjects(db);
    const user = c.get("user");
    const csrf = await csrfTokenForUser(c);

    return htmlResponse(
      c,
      <ProjectsPage
        projects={projectViews}
        user={user}
        csrf={csrf}
        flash={flashOf(c)}
        confirm={c.req.query("confirm") ?? null}
      />,
    );
  });

  router.get("/admin/scopes", ownerGuard(), async (c) => {
    const db = getClient(c.env.DB);
    const [scopeRows, candidates, projectRows, appRows] = await Promise.all([
      listScopes(db, {}),
      loadCandidates(db),
      listProjects(db),
      loadApps(db),
    ]);
    const user = c.get("user");
    const csrf = await csrfTokenForUser(c);

    return htmlResponse(
      c,
      <ScopesPage
        scopes={scopeRows}
        candidates={candidates}
        projects={projectRows}
        apps={appRows}
        user={user}
        csrf={csrf}
        flash={flashOf(c)}
        confirm={c.req.query("confirm") ?? null}
      />,
    );
  });

  router.get("/admin/audit", ownerGuard(), async (c) => {
    const db = getClient(c.env.DB);
    const { filters, query } = readAuditFilters(c);
    const [page, projectRows] = await Promise.all([listEvents(db, query), listProjects(db)]);
    const user = c.get("user");
    const csrf = await csrfTokenForUser(c);

    return htmlResponse(
      c,
      <AuditPage
        events={page.events}
        nextOffset={page.nextOffset}
        projects={projectRows}
        filters={filters}
        user={user}
        csrf={csrf}
        flash={flashOf(c)}
      />,
    );
  });

  router.get("/admin/chat", ownerGuard(), async (c) => {
    const db = getClient(c.env.DB);
    const page = await listAdminChatRooms(db, { limit: 100, offset: 0 });
    const user = c.get("user");
    const csrf = await csrfTokenForUser(c);

    return htmlResponse(
      c,
      <ChatRoomsPage
        rooms={page.rooms}
        user={user}
        csrf={csrf}
        flash={flashOf(c)}
        confirm={c.req.query("confirm") ?? null}
      />,
    );
  });

  // -- form actions (plans/11-admin-ui.md) ---------------------------------

  router.post("/admin/logout", ownerGuard(), async (c) => {
    if (!(await verifyRequestCsrf(c))) {
      return csrfForbidden(c);
    }

    const db = getClient(c.env.DB);
    const user = c.get("user");
    const token = sessionToken(c);
    if (token !== null) {
      await db.delete(sessions).where(eq(sessions.tokenHash, await hashToken(token)));
    }

    await writeAudit(db, { actorId: user.id, action: "logout", ...requestMeta(c) });
    deleteCookie(c, SESSION_COOKIE, { path: "/" });
    return c.redirect("/admin/login", 302);
  });

  router.post("/admin/slots/create", ownerGuard(), async (c) => {
    if (!(await verifyRequestCsrf(c))) {
      return csrfForbidden(c);
    }

    const form = await readForm(c);
    const identity = form.one("identity") ?? "";
    const name = form.one("name");
    const parsed = ZSlotCreate.safeParse({
      // A value with "@" is an email; anything else is a GitHub username.
      ...(identity.includes("@") ? { email: identity } : { githubLogin: identity }),
      ...(name === undefined ? {} : { name }),
    });
    if (!parsed.success) {
      return back(c, "/admin/slots", { error: "VALIDATION" });
    }

    const result = await createSlot(
      getClient(c.env.DB),
      parsed.data,
      c.get("user"),
      auditContext(c),
    );
    return finish(c, "/admin/slots", "slot_created", result);
  });

  router.post("/admin/slots/:id/delete", ownerGuard(), async (c) => {
    if (!(await verifyRequestCsrf(c))) {
      return csrfForbidden(c);
    }

    const result = await deleteSlot(
      getClient(c.env.DB),
      c.req.param("id"),
      c.get("user"),
      auditContext(c),
    );
    return finish(c, "/admin/slots", "slot_deleted", result);
  });

  router.post("/admin/slots/:id/reset", ownerGuard(), async (c) => {
    if (!(await verifyRequestCsrf(c))) {
      return csrfForbidden(c);
    }

    const result = await resetSlot(
      getClient(c.env.DB),
      c.req.param("id"),
      c.get("user"),
      auditContext(c),
    );
    return finish(c, "/admin/slots", "slot_reset", result);
  });

  router.post("/admin/admins/create", ownerGuard(), async (c) => {
    if (!(await verifyRequestCsrf(c))) {
      return csrfForbidden(c);
    }

    const form = await readForm(c);
    const parsed = ZAdminCreate.safeParse({ userId: form.one("userId") });
    if (!parsed.success) {
      return back(c, "/admin/admins", { error: "VALIDATION" });
    }

    const result = await createAdmin(
      getClient(c.env.DB),
      parsed.data,
      c.get("user"),
      auditContext(c),
    );
    return finish(c, "/admin/admins", "admin_created", result);
  });

  router.post("/admin/admins/:id/remove", ownerGuard(), async (c) => {
    if (!(await verifyRequestCsrf(c))) {
      return csrfForbidden(c);
    }

    const result = await demoteAdmin(
      getClient(c.env.DB),
      c.req.param("id"),
      c.get("user"),
      auditContext(c),
    );
    return finish(c, "/admin/admins", "admin_removed", result);
  });

  router.post("/admin/projects/create", ownerGuard(), async (c) => {
    if (!(await verifyRequestCsrf(c))) {
      return csrfForbidden(c);
    }

    const form = await readForm(c);
    const parsed = ZProjectCreate.safeParse({ name: form.one("name") });
    if (!parsed.success) {
      return back(c, "/admin/projects", { error: "VALIDATION" });
    }

    const result = await createProject(
      getClient(c.env.DB),
      parsed.data,
      c.get("user"),
      auditContext(c),
    );
    return finish(c, "/admin/projects", "project_created", result);
  });

  router.post("/admin/projects/:id/delete", ownerGuard(), async (c) => {
    if (!(await verifyRequestCsrf(c))) {
      return csrfForbidden(c);
    }

    const result = await deleteProject(
      getClient(c.env.DB),
      c.req.param("id"),
      c.get("user"),
      auditContext(c),
    );
    return finish(c, "/admin/projects", "project_deleted", result);
  });

  router.post("/admin/projects/:id/apps/create", ownerGuard(), async (c) => {
    if (!(await verifyRequestCsrf(c))) {
      return csrfForbidden(c);
    }

    const form = await readForm(c);
    const parsed = ZAppCreate.safeParse({ name: form.one("name") });
    if (!parsed.success) {
      return back(c, "/admin/projects", { error: "VALIDATION" });
    }

    const result = await createApp(
      getClient(c.env.DB),
      c.req.param("id"),
      parsed.data,
      c.get("user"),
      auditContext(c),
    );
    return finish(c, "/admin/projects", "app_created", result);
  });

  router.post("/admin/projects/:id/apps/:appId/delete", ownerGuard(), async (c) => {
    if (!(await verifyRequestCsrf(c))) {
      return csrfForbidden(c);
    }

    const result = await deleteApp(
      getClient(c.env.DB),
      c.req.param("id"),
      c.req.param("appId"),
      c.get("user"),
      auditContext(c),
    );
    return finish(c, "/admin/projects", "app_deleted", result);
  });

  router.post("/admin/projects/:id/envs/create", ownerGuard(), async (c) => {
    if (!(await verifyRequestCsrf(c))) {
      return csrfForbidden(c);
    }

    const form = await readForm(c);
    const parsed = ZEnvironmentCreate.safeParse({
      name: form.one("name"),
      fileType: form.one("fileType"),
    });
    if (!parsed.success) {
      return back(c, "/admin/projects", { error: "VALIDATION" });
    }

    const result = await createEnvironment(
      getClient(c.env.DB),
      c.req.param("id"),
      parsed.data,
      c.get("user"),
      auditContext(c),
    );
    return finish(c, "/admin/projects", "env_created", result);
  });

  router.post("/admin/projects/:id/envs/:envId/delete", ownerGuard(), async (c) => {
    if (!(await verifyRequestCsrf(c))) {
      return csrfForbidden(c);
    }

    const result = await deleteEnvironment(
      getClient(c.env.DB),
      c.req.param("id"),
      c.req.param("envId"),
      c.get("user"),
      auditContext(c),
    );
    return finish(c, "/admin/projects", "env_deleted", result);
  });

  router.post("/admin/scopes/set", ownerGuard(), async (c) => {
    if (!(await verifyRequestCsrf(c))) {
      return csrfForbidden(c);
    }

    const form = await readForm(c);
    const parsed = ZScopeSet.safeParse({
      userId: form.one("userId"),
      projectId: form.one("projectId"),
      canRead: form.checked("canRead"),
      canWrite: form.checked("canWrite"),
      appIds: form.many("appIds"),
    });
    if (!parsed.success) {
      return back(c, "/admin/scopes", { error: "VALIDATION" });
    }

    const result = await setScope(getClient(c.env.DB), parsed.data, c.get("user"), auditContext(c));
    return finish(c, "/admin/scopes", "scope_saved", result);
  });

  router.post("/admin/scopes/:scopeId/delete", ownerGuard(), async (c) => {
    if (!(await verifyRequestCsrf(c))) {
      return csrfForbidden(c);
    }

    const result = await deleteScope(
      getClient(c.env.DB),
      c.req.param("scopeId"),
      c.get("user"),
      auditContext(c),
    );
    return finish(c, "/admin/scopes", "scope_deleted", result);
  });

  router.post("/admin/chat/:roomId/close", ownerGuard(), async (c) => {
    if (!(await verifyRequestCsrf(c))) {
      return csrfForbidden(c);
    }

    const result = await closeChatRoom(
      c.env,
      getClient(c.env.DB),
      c.req.param("roomId"),
      c.get("user"),
      requestMeta(c),
    );
    return finish(c, "/admin/chat", "room_closed", result);
  });

  return router;
}
