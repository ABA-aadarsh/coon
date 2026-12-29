import { applyD1Migrations, env } from "cloudflare:test";
import { eq } from "drizzle-orm";
import { Hono } from "hono";
import { afterAll, afterEach, beforeAll, describe, expect, it } from "vitest";
import { csrfField, csrfTokenFor, sessionToken, verifyCsrf } from "../src/admin-ui/csrf";
import { adminUiRouter } from "../src/admin-ui/routes";
import { getClient } from "../src/db/client";
import {
  apps,
  auditLog,
  envDocs,
  environments,
  oauthChallenges,
  projects,
  serverMeta,
  users,
} from "../src/db/schema";
import type { TWorkerEnv } from "../src/env";
import { encryptDoc, initCrypto } from "../src/lib/crypto";
import { create as createSession } from "../src/lib/sessions";
import type { HonoAppEnv } from "../src/middleware/auth";
import { oauthRouter } from "../src/routes/oauth";
import type { TRole, TUser } from "../src/types";
import { installGitHubMock, type TGitHubMock, uninstallGitHubMock } from "./github-mock";

/**
 * Owner web UI integration (plans/12-server-testing.md "UI", plans/11-admin-ui.md):
 * cookie auth, owner-only page gate, form actions through the shared handlers,
 * CSRF, the web login roundtrip and the hard rule that no env value ever reaches
 * an admin page.
 *
 * The router is mounted on a bare app like the API tests do — `src/index.ts`
 * wiring happens in a later wave — so requests walk the real middleware chain.
 */

const BASE = "https://coon.test";

const CLIENT_ID = "test-client-id";

const OWNER_EMAIL = "owner@test.dev";

/** Server name as recorded in `server_meta` — deliberately different from the env. */
const STORED_SERVER_NAME = "db-coon";

const ENV: TWorkerEnv = {
  COON_SERVER_NAME: "coon",
  COON_OWNER_EMAIL: OWNER_EMAIL,
  COON_MASTER_KEY: "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=",
  COON_GITHUB_CLIENT_ID: CLIENT_ID,
  COON_GITHUB_CLIENT_SECRET: "test-secret",
  DB: env.DB,
  CHAT_ROOM: env.CHAT_ROOM,
};

const app = new Hono<HonoAppEnv>();
app.route("/", adminUiRouter());
app.route("/", oauthRouter);

const db = getClient(env.DB);

let mock: TGitHubMock;

beforeAll(async () => {
  await applyD1Migrations(env.DB, env.TEST_MIGRATIONS);
  // The router is mounted bare (no boot guard), so seed the first-boot row the
  // dashboard reads its server name from (plans/02-data-model.md Bootstrap #2).
  await db.insert(serverMeta).values({
    id: 1,
    serverName: STORED_SERVER_NAME,
    schemaVersion: 2,
    createdAt: Date.now(),
  });
  await initCrypto(ENV.COON_MASTER_KEY ?? "");
  mock = await installGitHubMock();
});

afterEach(() => {
  mock.reset();
});

afterAll(() => {
  uninstallGitHubMock();
});

// ---------------------------------------------------------------------------
// HTTP helpers
// ---------------------------------------------------------------------------

type TGetOptions = {
  readonly token?: string;
  readonly ip?: string;
  /** Env override for one request — proves DB-recorded identity beats live env. */
  readonly env?: TWorkerEnv;
};

async function get(path: string, options: TGetOptions = {}): Promise<Response> {
  const headers: Record<string, string> = {};
  if (options.token !== undefined) {
    headers.cookie = `coon_session=${options.token}`;
  }
  if (options.ip !== undefined) {
    headers["cf-connecting-ip"] = options.ip;
  }
  return await app.request(`${BASE}${path}`, { method: "GET", headers }, options.env ?? ENV);
}

async function postForm(
  path: string,
  form: Readonly<Record<string, string | readonly string[]>>,
  options: TGetOptions = {},
): Promise<Response> {
  const headers: Record<string, string> = {
    "content-type": "application/x-www-form-urlencoded",
    "user-agent": "coon-test",
  };
  if (options.token !== undefined) {
    headers.cookie = `coon_session=${options.token}`;
  }
  if (options.ip !== undefined) {
    headers["cf-connecting-ip"] = options.ip;
  }

  const body = new URLSearchParams();
  for (const [key, value] of Object.entries(form)) {
    if (typeof value === "string") {
      body.append(key, value);
    } else {
      for (const item of value) {
        body.append(key, item);
      }
    }
  }

  return await app.request(
    `${BASE}${path}`,
    { method: "POST", headers, body: body.toString() },
    ENV,
  );
}

/** Fresh rate-limit bucket per request (the oauth routes count per IP). */
function freshIp(): string {
  return `ip-${crypto.randomUUID()}`;
}

const CSRF_INPUT = /name="csrf" value="([0-9a-f]{64})"/;

/** Reads the CSRF token out of a rendered page, exactly as a browser form would. */
async function scrapeCsrf(path: string, token: string): Promise<string> {
  const response = await get(path, { token });
  expect(response.status).toBe(200);
  const match = CSRF_INPUT.exec(await response.text());
  if (match?.[1] === undefined) {
    throw new Error(`no csrf input on ${path}`);
  }
  return match[1];
}

// ---------------------------------------------------------------------------
// DB helpers
// ---------------------------------------------------------------------------

async function insertUser(
  role: TRole,
  options: {
    readonly email: string;
    readonly githubId?: string | null;
    readonly name?: string;
  },
): Promise<TUser> {
  const id = crypto.randomUUID();
  const at = Date.now();
  const user: TUser = {
    id,
    email: options.email,
    githubLogin: null,
    name: options.name ?? null,
    role,
    createdAt: at,
    updatedAt: at,
  };
  await db.insert(users).values({
    ...user,
    githubId: options.githubId === undefined ? `sub-${id}` : options.githubId,
  });
  return user;
}

async function latestAuditAction(action: string): Promise<number> {
  const rows = await env.DB.prepare("SELECT COUNT(*) AS n FROM audit_log WHERE action = ?")
    .bind(action)
    .first<{ n: number }>();
  return rows?.n ?? 0;
}

type TSeed = {
  readonly owner: TUser;
  readonly admin: TUser;
  readonly ownerToken: string;
  readonly adminToken: string;
};

let seed: TSeed;

beforeAll(async () => {
  const owner = await insertUser("owner", {
    email: OWNER_EMAIL,
    githubId: "9001",
    name: "Owner",
  });
  const admin = await insertUser("admin", { email: "admin@test.dev", name: "Admin" });

  seed = {
    owner,
    admin,
    ownerToken: (await createSession(db, owner.id)).token,
    adminToken: (await createSession(db, admin.id)).token,
  };
});

// ---------------------------------------------------------------------------
// Auth gates
// ---------------------------------------------------------------------------

describe("page gate", () => {
  it("redirects to the login page without a session cookie", async () => {
    for (const path of ["/admin", "/admin/slots", "/admin/admins", "/admin/projects"]) {
      const response = await get(path);
      expect(response.status).toBe(302);
      expect(response.headers.get("location")).toBe("/admin/login");
    }
  });

  it("rejects an unknown session token with a redirect too", async () => {
    const response = await get("/admin", { token: "not-a-real-token" });
    expect(response.status).toBe(302);
    expect(response.headers.get("location")).toBe("/admin/login");
  });

  it("renders the dashboard for the owner with the counts", async () => {
    const response = await get("/admin", { token: seed.ownerToken });
    expect(response.status).toBe(200);
    expect(response.headers.get("content-security-policy")).toBe(
      "default-src 'self'; style-src 'unsafe-inline'",
    );

    const body = await response.text();
    expect(body).toContain("coon admin — dashboard");
    expect(body).toContain(OWNER_EMAIL);
    expect(body).toContain(`logged in as ${OWNER_EMAIL}`);
    // Both seeded users exist: the users count is at least 2.
    expect(body).toMatch(/users<\/td><td>[2-9]\d*/);
    expect(body).not.toContain("<script");
  });

  it("reads the server name and owner email from the database, not the live env", async () => {
    // Both are fixed at first boot (plans/02-data-model.md, plans/16-release.md):
    // a stale env value must not rename the server or move ownership.
    const staleEnv: TWorkerEnv = {
      ...ENV,
      COON_SERVER_NAME: "stale-env-name",
      COON_OWNER_EMAIL: "stale-env@test.dev",
    };

    const response = await get("/admin", { token: seed.ownerToken, env: staleEnv });
    expect(response.status).toBe(200);

    const body = await response.text();
    expect(body).toContain(`<h1>${STORED_SERVER_NAME}</h1>`);
    expect(body).toContain(`owner: <code>${OWNER_EMAIL}</code>`);
    expect(body).not.toContain(staleEnv.COON_SERVER_NAME);
    expect(body).not.toContain(staleEnv.COON_OWNER_EMAIL);
  });

  it("advertises only real CLI commands (no `coon env get`)", async () => {
    const body = await (await get("/admin", { token: seed.ownerToken })).text();
    expect(body).not.toContain("coon env get");
    expect(body).toContain("coon sync");
    expect(body).toContain("coon push");
  });

  it("shows the owner-only 403 page to an admin", async () => {
    const response = await get("/admin", { token: seed.adminToken });
    expect(response.status).toBe(403);
    expect(response.headers.get("content-security-policy")).toBe(
      "default-src 'self'; style-src 'unsafe-inline'",
    );
    const body = await response.text();
    expect(body).toContain("403 FORBIDDEN");
    expect(body).toContain("owner only");
    expect(body).not.toContain(OWNER_EMAIL);
  });

  it("lists slots with claimed state on the slots page", async () => {
    const response = await get("/admin/slots", { token: seed.ownerToken });
    expect(response.status).toBe(200);
    const body = await response.text();
    expect(body).toContain(OWNER_EMAIL);
    expect(body).toContain("owner (immutable)");
    expect(body).toContain("create slot");
  });
});

// ---------------------------------------------------------------------------
// Login flow
// ---------------------------------------------------------------------------

describe("login", () => {
  it("redirects to GitHub with the client id, PKCE challenge and a state stored server-side", async () => {
    const response = await get("/admin/login");
    expect(response.status).toBe(302);

    const location = response.headers.get("location");
    expect(location).not.toBeNull();
    const url = new URL(location ?? "");
    expect(url.origin).toBe("https://github.com");
    expect(url.pathname).toBe("/login/oauth/authorize");
    expect(url.searchParams.get("client_id")).toBe(CLIENT_ID);
    expect(url.searchParams.get("redirect_uri")).toBe(`${BASE}/api/v1/oauth/web/callback`);
    expect(url.searchParams.get("scope")).toBe("read:user user:email");
    expect(url.searchParams.get("code_challenge_method")).toBe("S256");
    expect(url.searchParams.get("code_challenge")).toBeTruthy();

    const state = url.searchParams.get("state");
    expect(state).not.toBeNull();

    const [row] = await db
      .select()
      .from(oauthChallenges)
      .where(eq(oauthChallenges.state, state ?? ""))
      .limit(1);
    expect(row).toBeDefined();
    expect(row?.codeVerifier).not.toBeNull();
    expect(row?.codeChallenge).toBe(url.searchParams.get("code_challenge"));
    expect(row?.redirectUri).toBe(`${BASE}/api/v1/oauth/web/callback`);
  });

  it("renders the mapped message for a failed login", async () => {
    const response = await get("/admin/login?error=FORBIDDEN");
    expect(response.status).toBe(200);
    const body = await response.text();
    expect(body).toContain("not permitted");
    expect(body).toContain('href="/admin/login"');
    expect(body).not.toContain("<script");
  });

  it("completes a web login and sets the session cookie", async () => {
    mock.setIdentity({
      id: 9001,
      login: "web-owner",
      email: OWNER_EMAIL,
      name: "Owner",
    });

    const start = await get("/admin/login");
    const state = new URL(start.headers.get("location") ?? "").searchParams.get("state");
    expect(state).not.toBeNull();

    const callback = await get(
      `/api/v1/oauth/web/callback?code=mock-code&state=${encodeURIComponent(state ?? "")}`,
      { ip: freshIp() },
    );

    expect(callback.status).toBe(302);
    expect(callback.headers.get("location")).toBe("/admin");

    const cookie = callback.headers.get("set-cookie");
    expect(cookie).toContain("coon_session=");
    const token = /coon_session=([^;]+)/.exec(cookie ?? "")?.[1];
    expect(token).toBeTruthy();

    const page = await get("/admin", { token: token ?? "" });
    expect(page.status).toBe(200);
  });

  it("sends a non-owner web login back to the login page with an error", async () => {
    mock.setIdentity({
      id: 5002,
      login: "web-admin",
      email: seed.admin.email ?? "",
      name: "Admin",
    });

    const start = await get("/admin/login");
    const state = new URL(start.headers.get("location") ?? "").searchParams.get("state");
    const callback = await get(
      `/api/v1/oauth/web/callback?code=mock-code&state=${encodeURIComponent(state ?? "")}`,
      { ip: freshIp() },
    );

    expect(callback.status).toBe(302);
    expect(callback.headers.get("location")).toBe("/admin/login?error=FORBIDDEN");
  });
});

// ---------------------------------------------------------------------------
// CSRF helpers
// ---------------------------------------------------------------------------

describe("csrf", () => {
  it("derives a stable 64-char hex token per session", async () => {
    const first = await csrfTokenFor("session-a");
    const again = await csrfTokenFor("session-a");
    const other = await csrfTokenFor("session-b");

    expect(first).toBe(again);
    expect(first).not.toBe(other);
    expect(first).toMatch(/^[0-9a-f]{64}$/);
  });

  it("verifies only the matching token and fails closed on missing input", async () => {
    const token = await csrfTokenFor("session-a");
    expect(await verifyCsrf("session-a", token)).toBe(true);
    expect(await verifyCsrf("session-a", token.toUpperCase())).toBe(true);
    expect(await verifyCsrf("session-a", "0".repeat(64))).toBe(false);
    expect(await verifyCsrf("session-a", "abc")).toBe(false);
    expect(await verifyCsrf("session-a", undefined)).toBe(false);
    expect(await verifyCsrf(null, token)).toBe(false);
    expect(await verifyCsrf("session-b", token)).toBe(false);
  });

  it("renders a hidden input and refuses non-digest values", () => {
    const html = String(csrfField("a".repeat(64)));
    expect(html).toBe(`<input type="hidden" name="csrf" value="${"a".repeat(64)}">`);
    expect(() => csrfField("not-a-digest")).toThrow();
  });

  it("reads the session cookie through the shared helper", async () => {
    const probe = new Hono<HonoAppEnv>();
    probe.get("/probe", (c) => c.json({ token: sessionToken(c) }));

    const absent = await probe.request(`${BASE}/probe`, {}, ENV);
    expect(await absent.json()).toEqual({ token: null });

    const present = await probe.request(
      `${BASE}/probe`,
      { headers: { cookie: "coon_session=probe-token" } },
      ENV,
    );
    expect(await present.json()).toEqual({ token: "probe-token" });
  });

  it("rejects form posts without a valid csrf token", async () => {
    const missing = await postForm(
      "/admin/slots/create",
      { identity: "csrf-missing@test.dev" },
      { token: seed.ownerToken },
    );
    expect(missing.status).toBe(403);
    expect(await missing.text()).toContain("invalid or missing csrf token");

    const wrong = await postForm(
      "/admin/slots/create",
      { identity: "csrf-wrong@test.dev", csrf: "0".repeat(64) },
      { token: seed.ownerToken },
    );
    expect(wrong.status).toBe(403);

    // Neither attempt created a slot.
    const rows = await db
      .select({ id: users.id })
      .from(users)
      .where(eq(users.email, "csrf-missing@test.dev"));
    expect(rows).toEqual([]);
  });
});

// ---------------------------------------------------------------------------
// Form actions
// ---------------------------------------------------------------------------

describe("form actions", () => {
  it("creates a slot through the form and audits it", async () => {
    const csrf = await scrapeCsrf("/admin/slots", seed.ownerToken);
    const before = await latestAuditAction("slot.created");

    const response = await postForm(
      "/admin/slots/create",
      { identity: "new-slot@test.dev", name: "New Slot", csrf },
      { token: seed.ownerToken },
    );

    expect(response.status).toBe(302);
    expect(response.headers.get("location")).toBe("/admin/slots?ok=slot_created");

    const [row] = await db
      .select()
      .from(users)
      .where(eq(users.email, "new-slot@test.dev"))
      .limit(1);
    expect(row?.role).toBe("user");
    expect(row?.githubId).toBeNull();
    expect(row?.name).toBe("New Slot");

    expect(await latestAuditAction("slot.created")).toBe(before + 1);

    const page = await get("/admin/slots?ok=slot_created", { token: seed.ownerToken });
    expect(await page.text()).toContain("Slot created.");
  });

  it("creates a slot from a GitHub username through the form", async () => {
    const csrf = await scrapeCsrf("/admin/slots", seed.ownerToken);
    const login = `octo-${uuid().slice(0, 6)}`;

    const response = await postForm(
      "/admin/slots/create",
      { identity: login, csrf },
      { token: seed.ownerToken },
    );
    expect(response.status).toBe(302);
    expect(response.headers.get("location")).toBe("/admin/slots?ok=slot_created");

    const [row] = await db.select().from(users).where(eq(users.githubLogin, login)).limit(1);
    expect(row?.email).toBeNull();
    expect(row?.githubId).toBeNull();
    expect(row?.role).toBe("user");
  });

  it("reports a duplicate slot as a CONFLICT flash", async () => {
    const csrf = await scrapeCsrf("/admin/slots", seed.ownerToken);
    const response = await postForm(
      "/admin/slots/create",
      { identity: OWNER_EMAIL, csrf },
      { token: seed.ownerToken },
    );

    expect(response.status).toBe(302);
    expect(response.headers.get("location")).toBe("/admin/slots?error=CONFLICT");

    const page = await get("/admin/slots?error=CONFLICT", { token: seed.ownerToken });
    expect(await page.text()).toContain("that already exists");
  });

  it("creates a project and deletes it through the two-step confirm", async () => {
    const csrf = await scrapeCsrf("/admin/projects", seed.ownerToken);
    const name = `proj-${crypto.randomUUID().slice(0, 8)}`;

    const created = await postForm(
      "/admin/projects/create",
      { name, csrf },
      { token: seed.ownerToken },
    );
    expect(created.status).toBe(302);
    expect(created.headers.get("location")).toBe("/admin/projects?ok=project_created");

    const [project] = await db.select().from(projects).where(eq(projects.name, name)).limit(1);
    expect(project).toBeDefined();
    const projectId = project?.id ?? "";

    // The plain page offers the link, not the destructive form.
    const plain = await get("/admin/projects", { token: seed.ownerToken });
    const plainBody = await plain.text();
    expect(plainBody).toContain(name);
    expect(plainBody).toContain(`href="/admin/projects?confirm=project%3A${projectId}"`);
    expect(plainBody).not.toContain(`/admin/projects/${projectId}/delete`);

    // The confirm state renders the POST form.
    const confirming = await get(
      `/admin/projects?confirm=${encodeURIComponent(`project:${projectId}`)}`,
      { token: seed.ownerToken },
    );
    const confirmBody = await confirming.text();
    expect(confirmBody).toContain("delete this project");
    expect(confirmBody).toContain(`action="/admin/projects/${projectId}/delete"`);

    const deleted = await postForm(
      `/admin/projects/${projectId}/delete`,
      { csrf },
      { token: seed.ownerToken },
    );
    expect(deleted.status).toBe(302);
    expect(deleted.headers.get("location")).toBe("/admin/projects?ok=project_deleted");

    const [gone] = await db
      .select({ id: projects.id })
      .from(projects)
      .where(eq(projects.id, projectId));
    expect(gone).toBeUndefined();
  });

  it("logs out, deleting the session row and clearing the cookie", async () => {
    const token = (await createSession(db, seed.owner.id)).token;
    const csrf = await scrapeCsrf("/admin", token);

    const response = await postForm("/admin/logout", { csrf }, { token });
    expect(response.status).toBe(302);
    expect(response.headers.get("location")).toBe("/admin/login");
    expect(response.headers.get("set-cookie")).toContain("coon_session=");

    const after = await get("/admin", { token });
    expect(after.status).toBe(302);
    expect(after.headers.get("location")).toBe("/admin/login");
  });
});

// ---------------------------------------------------------------------------
// Remaining form actions + page states
// ---------------------------------------------------------------------------

const uuid = (): string => crypto.randomUUID();

async function createProjectViaForm(token: string): Promise<string> {
  const csrf = await scrapeCsrf("/admin/projects", token);
  const name = `proj-${uuid().slice(0, 8)}`;
  const response = await postForm("/admin/projects/create", { name, csrf }, { token });
  expect(response.status).toBe(302);
  const [row] = await db.select().from(projects).where(eq(projects.name, name)).limit(1);
  if (row === undefined) {
    throw new Error("project was not created");
  }
  return row.id;
}

describe("form actions (rest)", () => {
  it("renders the generic flash for unmapped keys", async () => {
    const ok = await get("/admin/slots?ok=unmapped_key", { token: seed.ownerToken });
    expect(await ok.text()).toContain("request completed");

    const error = await get("/admin/slots?error=UNMAPPED_CODE", { token: seed.ownerToken });
    expect(await error.text()).toContain("request failed");
  });

  it("resets and deletes a slot through the two-step confirm state", async () => {
    const email = `slot-${uuid().slice(0, 8)}@test.dev`;
    const csrf = await scrapeCsrf("/admin/slots", seed.ownerToken);
    const created = await postForm(
      "/admin/slots/create",
      { identity: email, csrf },
      { token: seed.ownerToken },
    );
    expect(created.headers.get("location")).toBe("/admin/slots?ok=slot_created");

    const [slot] = await db.select().from(users).where(eq(users.email, email)).limit(1);
    if (slot === undefined) {
      throw new Error("slot was not created");
    }
    await db
      .update(users)
      .set({ githubId: `sub-${uuid()}` })
      .where(eq(users.id, slot.id));

    const confirming = await get(`/admin/slots?confirm=${encodeURIComponent(`slot:${slot.id}`)}`, {
      token: seed.ownerToken,
    });
    const confirmBody = await confirming.text();
    expect(confirmBody).toContain(`action="/admin/slots/${slot.id}/delete"`);
    expect(confirmBody).toContain(`action="/admin/slots/${slot.id}/reset"`);

    const reset = await postForm(
      `/admin/slots/${slot.id}/reset`,
      { csrf },
      { token: seed.ownerToken },
    );
    expect(reset.status).toBe(302);
    expect(reset.headers.get("location")).toBe("/admin/slots?ok=slot_reset");
    const [resetRow] = await db.select().from(users).where(eq(users.id, slot.id));
    expect(resetRow?.githubId).toBeNull();

    const deleted = await postForm(
      `/admin/slots/${slot.id}/delete`,
      { csrf },
      { token: seed.ownerToken },
    );
    expect(deleted.status).toBe(302);
    expect(deleted.headers.get("location")).toBe("/admin/slots?ok=slot_deleted");
    expect(await db.select().from(users).where(eq(users.id, slot.id))).toEqual([]);
  });

  it("promotes and demotes an admin", async () => {
    const candidate = await insertUser("user", {
      email: `promote-${uuid().slice(0, 8)}@test.dev`,
      name: "Candidate",
    });

    const csrf = await scrapeCsrf("/admin/admins", seed.ownerToken);
    const promote = await postForm(
      "/admin/admins/create",
      { userId: candidate.id, csrf },
      { token: seed.ownerToken },
    );
    expect(promote.status).toBe(302);
    expect(promote.headers.get("location")).toBe("/admin/admins?ok=admin_created");

    const [promoted] = await db.select().from(users).where(eq(users.id, candidate.id));
    expect(promoted?.role).toBe("admin");

    const confirming = await get(
      `/admin/admins?confirm=${encodeURIComponent(`admin:${candidate.id}`)}`,
      { token: seed.ownerToken },
    );
    const confirmBody = await confirming.text();
    expect(confirmBody).toContain(`action="/admin/admins/${candidate.id}/remove"`);

    const demote = await postForm(
      `/admin/admins/${candidate.id}/remove`,
      { csrf },
      { token: seed.ownerToken },
    );
    expect(demote.status).toBe(302);
    expect(demote.headers.get("location")).toBe("/admin/admins?ok=admin_removed");

    const [demoted] = await db.select().from(users).where(eq(users.id, candidate.id));
    expect(demoted?.role).toBe("user");
  });

  it("creates and deletes apps and environments", async () => {
    const projectId = await createProjectViaForm(seed.ownerToken);
    const csrf = await scrapeCsrf("/admin/projects", seed.ownerToken);

    const appCreated = await postForm(
      `/admin/projects/${projectId}/apps/create`,
      { name: "web", csrf },
      { token: seed.ownerToken },
    );
    expect(appCreated.status).toBe(302);
    expect(appCreated.headers.get("location")).toBe("/admin/projects?ok=app_created");

    const envCreated = await postForm(
      `/admin/projects/${projectId}/envs/create`,
      { name: "staging", fileType: ".dev.vars", csrf },
      { token: seed.ownerToken },
    );
    expect(envCreated.status).toBe(302);
    expect(envCreated.headers.get("location")).toBe("/admin/projects?ok=env_created");

    const [app] = await db.select().from(apps).where(eq(apps.projectId, projectId)).limit(1);
    const [environment] = await db
      .select()
      .from(environments)
      .where(eq(environments.projectId, projectId))
      .limit(1);
    if (app === undefined || environment === undefined) {
      throw new Error("app or environment was not created");
    }
    expect(environment.fileType).toBe(".dev.vars");

    const confirmApp = await get(`/admin/projects?confirm=${encodeURIComponent(`app:${app.id}`)}`, {
      token: seed.ownerToken,
    });
    expect(await confirmApp.text()).toContain(
      `action="/admin/projects/${projectId}/apps/${app.id}/delete"`,
    );

    const confirmEnv = await get(
      `/admin/projects?confirm=${encodeURIComponent(`env:${environment.id}`)}`,
      { token: seed.ownerToken },
    );
    expect(await confirmEnv.text()).toContain(
      `action="/admin/projects/${projectId}/envs/${environment.id}/delete"`,
    );

    const appDeleted = await postForm(
      `/admin/projects/${projectId}/apps/${app.id}/delete`,
      { csrf },
      { token: seed.ownerToken },
    );
    expect(appDeleted.headers.get("location")).toBe("/admin/projects?ok=app_deleted");

    const envDeleted = await postForm(
      `/admin/projects/${projectId}/envs/${environment.id}/delete`,
      { csrf },
      { token: seed.ownerToken },
    );
    expect(envDeleted.headers.get("location")).toBe("/admin/projects?ok=env_deleted");
  });

  it("sets and removes a scope", async () => {
    const projectId = await createProjectViaForm(seed.ownerToken);
    const csrf = await scrapeCsrf("/admin/projects", seed.ownerToken);
    const appCreated = await postForm(
      `/admin/projects/${projectId}/apps/create`,
      { name: "api", csrf },
      { token: seed.ownerToken },
    );
    expect(appCreated.status).toBe(302);

    const [app] = await db.select().from(apps).where(eq(apps.projectId, projectId)).limit(1);
    const candidate = await insertUser("user", {
      email: `scope-${uuid().slice(0, 8)}@test.dev`,
    });
    if (app === undefined) {
      throw new Error("app was not created");
    }

    const scopeCsrf = await scrapeCsrf("/admin/scopes", seed.ownerToken);
    const saved = await postForm(
      "/admin/scopes/set",
      {
        userId: candidate.id,
        projectId,
        canRead: "on",
        appIds: [app.id],
        csrf: scopeCsrf,
      },
      { token: seed.ownerToken },
    );
    expect(saved.status).toBe(302);
    expect(saved.headers.get("location")).toBe("/admin/scopes?ok=scope_saved");

    const scopePage = await get("/admin/scopes", { token: seed.ownerToken });
    const scopeBody = await scopePage.text();
    expect(scopeBody).toContain(candidate.email ?? "");
    expect(scopeBody).toContain("api");

    const scopeRow = await env.DB.prepare(
      "SELECT id FROM scopes WHERE user_id = ? AND project_id = ?",
    )
      .bind(candidate.id, projectId)
      .first<{ id: string }>();
    const scopeId = scopeRow?.id ?? "";

    const confirming = await get(
      `/admin/scopes?confirm=${encodeURIComponent(`scope:${scopeId}`)}`,
      { token: seed.ownerToken },
    );
    expect(await confirming.text()).toContain(`action="/admin/scopes/${scopeId}/delete"`);

    const removed = await postForm(
      `/admin/scopes/${scopeId}/delete`,
      { csrf: scopeCsrf },
      { token: seed.ownerToken },
    );
    expect(removed.status).toBe(302);
    expect(removed.headers.get("location")).toBe("/admin/scopes?ok=scope_deleted");
  });

  it("reports invalid form input as a VALIDATION flash", async () => {
    const csrf = await scrapeCsrf("/admin/projects", seed.ownerToken);
    const empty = await postForm(
      "/admin/projects/create",
      { name: "", csrf },
      { token: seed.ownerToken },
    );
    expect(empty.status).toBe(302);
    expect(empty.headers.get("location")).toBe("/admin/projects?error=VALIDATION");

    const badEnv = await postForm(
      `/admin/projects/${uuid()}/envs/create`,
      { name: "NOT-AN-ENV-NAME", fileType: "nope", csrf },
      { token: seed.ownerToken },
    );
    expect(badEnv.status).toBe(302);
    expect(badEnv.headers.get("location")).toBe("/admin/projects?error=VALIDATION");
  });

  it("refuses form actions from a non-owner", async () => {
    const response = await postForm(
      "/admin/projects/create",
      { name: "nope", csrf: "0".repeat(64) },
      { token: seed.adminToken },
    );
    expect(response.status).toBe(403);
    expect(await response.text()).toContain("owner only");
  });
});

// ---------------------------------------------------------------------------
// Audit page + no env values anywhere
// ---------------------------------------------------------------------------

describe("audit page", () => {
  it("renders events with their meta text", async () => {
    const response = await get("/admin/audit", { token: seed.ownerToken });
    expect(response.status).toBe(200);

    const body = await response.text();
    expect(body).toContain("slot.created");
    expect(body).toContain("new-slot@test.dev");
    expect(body).toContain("email");
    expect(body).toContain("filter");
  });

  it("never renders a planted env value on any admin page", async () => {
    const projectId = crypto.randomUUID();
    const appId = crypto.randomUUID();
    const environmentId = crypto.randomUUID();
    const at = Date.now();

    await db.insert(projects).values({
      id: projectId,
      name: `leak-${projectId.slice(0, 8)}`,
      createdBy: seed.owner.id,
      createdAt: at,
      updatedAt: at,
    });
    await db.insert(apps).values({
      id: appId,
      projectId,
      name: "api",
      createdAt: at,
      updatedAt: at,
    });
    await db.insert(environments).values({
      id: environmentId,
      projectId,
      name: "production",
      fileType: ".env",
      createdAt: at,
      updatedAt: at,
    });
    await db.insert(envDocs).values({
      id: crypto.randomUUID(),
      appId,
      environmentId,
      revision: 1,
      blob: await encryptDoc({ PLANTED_KEY_NAME: "PLANTED_VALUE_c0ffee" }),
      keyId: null,
      updatedAt: at,
      updatedBy: seed.owner.id,
    });

    const pages = [
      "/admin",
      "/admin/slots",
      "/admin/admins",
      "/admin/projects",
      "/admin/scopes",
      "/admin/audit",
    ];

    for (const path of pages) {
      const response = await get(path, { token: seed.ownerToken });
      expect(response.status).toBe(200);
      const body = await response.text();
      expect(body).not.toContain("PLANTED_VALUE_c0ffee");
      expect(body).not.toContain("PLANTED_KEY_NAME");
      expect(body).not.toContain("c1.");
      expect(body).not.toContain("<script");
    }

    // The projects page still shows the environment name and file type.
    const projectPage = await get("/admin/projects", { token: seed.ownerToken });
    const projectBody = await projectPage.text();
    expect(projectBody).toContain("production");
    expect(projectBody).toContain(".env");
  });

  it("filters audit events by project and paginates", async () => {
    const filtered = await get("/admin/audit?projectId=not-a-uuid", {
      token: seed.ownerToken,
    });
    // A malformed project filter degrades to an unfiltered page, not an error.
    expect(filtered.status).toBe(200);

    const next = await get("/admin/audit?offset=0&since=2000-01-01", {
      token: seed.ownerToken,
    });
    expect(next.status).toBe(200);
    expect(await next.text()).toContain("slot.");
  });

  it("pages through a full audit log and carries the active filters", async () => {
    const at = Date.now();
    const rows = Array.from({ length: 55 }, (_, index) => ({
      id: uuid(),
      at: at - index,
      actorId: seed.owner.id,
      action: "login",
      projectId: null,
      appId: null,
      environmentId: null,
      meta: null,
      ip: null,
      userAgent: null,
    }));
    // D1 caps bound parameters per statement; eight rows (80 params) fit.
    for (let start = 0; start < rows.length; start += 8) {
      await db.insert(auditLog).values(rows.slice(start, start + 8));
    }

    const first = await get("/admin/audit?since=2000-01-01", { token: seed.ownerToken });
    expect(first.status).toBe(200);
    const firstBody = await first.text();
    expect(firstBody).toContain("next page");
    expect(firstBody).toContain("since=2000-01-01");
    expect(firstBody).toContain("offset=50");

    const second = await get("/admin/audit?since=2000-01-01&offset=50", {
      token: seed.ownerToken,
    });
    expect(second.status).toBe(200);
  });
});
