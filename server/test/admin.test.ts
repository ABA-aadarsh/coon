import { applyD1Migrations, env } from "cloudflare:test";
import { Hono } from "hono";
import { beforeAll, describe, expect, it } from "vitest";
import { getClient } from "../src/db/client";
import { envDocs, scopes, users } from "../src/db/schema";
import { type TErrorCode, ZErrorEnvelope } from "../src/lib/errors";
import { create as createSession } from "../src/lib/sessions";
import type { HonoAppEnv } from "../src/middleware/auth";
import {
  adminAdminsRoutes,
  createAdmin,
  demoteAdmin,
  ZAdminListResponse,
} from "../src/routes/admin/admins";
import { adminAuditRoutes, ZAuditListResponse } from "../src/routes/admin/audit";
import { adminProjectsRoutes, ZProjectListResponse } from "../src/routes/admin/projects";
import { adminScopesRoutes, type TScopeSet, ZScopeListResponse } from "../src/routes/admin/scopes";
import {
  adminSlotsRoutes,
  createSlot,
  deleteSlot,
  resetSlot,
  ZSlot,
  ZSlotListResponse,
} from "../src/routes/admin/slots";
import {
  type TApp,
  type TEnvironment,
  type TProject,
  type TRole,
  type TScope,
  type TUser,
  ZApp,
  ZEnvironment,
  ZProject,
  ZScope,
  ZUser,
} from "../src/types";

/**
 * Admin API integration over the real D1 schema (plans/12-server-testing.md).
 * The admin routers are mounted on a bare app — `src/index.ts` wiring is a
 * separate wave — each carrying its own `authMiddleware` + role gate, so the
 * 401/403 paths run exactly as production will run them.
 */
beforeAll(async () => {
  await applyD1Migrations(env.DB, env.TEST_MIGRATIONS);
});

const db = getClient(env.DB);

const BASE = "https://coon.test";

const app = new Hono<HonoAppEnv>();
app.route("/", adminSlotsRoutes);
app.route("/", adminAdminsRoutes);
app.route("/", adminProjectsRoutes);
app.route("/", adminScopesRoutes);
app.route("/", adminAuditRoutes);

// ---------------------------------------------------------------------------
// HTTP helpers
// ---------------------------------------------------------------------------

type TRequestOptions = {
  readonly token?: string;
  readonly body?: unknown;
};

type TMethod = "GET" | "POST" | "PUT" | "DELETE";

async function request(
  method: TMethod,
  path: string,
  options: TRequestOptions = {},
): Promise<Response> {
  const headers: Record<string, string> = {};
  if (options.token !== undefined) {
    headers.Authorization = `Bearer ${options.token}`;
  }
  const init: RequestInit = { method, headers };
  if (options.body !== undefined) {
    headers["Content-Type"] = "application/json";
    init.body = JSON.stringify(options.body);
  }
  return await app.request(`${BASE}${path}`, init, { DB: env.DB });
}

async function expectErrorEnvelope(
  response: Response,
  status: number,
  code: TErrorCode,
  details?: Record<string, unknown>,
): Promise<void> {
  expect(response.status).toBe(status);
  const envelope = ZErrorEnvelope.parse(await response.json());
  expect(envelope.error.code).toBe(code);
  if (details !== undefined) {
    expect(envelope.error.details).toEqual(details);
  }
}

// ---------------------------------------------------------------------------
// DB helpers
// ---------------------------------------------------------------------------

const uuid = (): string => crypto.randomUUID();

const unique = (prefix: string): string => `${prefix}-${uuid().slice(0, 8)}`;

async function count(sql: string, ...params: unknown[]): Promise<number> {
  const row = await env.DB.prepare(sql)
    .bind(...params)
    .first<{ n: number }>();
  return row?.n ?? 0;
}

type TAuditRecord = {
  readonly id: string;
  readonly at: number;
  readonly actor_id: string;
  readonly action: string;
  readonly project_id: string | null;
  readonly app_id: string | null;
  readonly environment_id: string | null;
  readonly meta: string | null;
};

async function auditRows(action: string): Promise<readonly TAuditRecord[]> {
  const { results } = await env.DB.prepare(
    "SELECT id, at, actor_id, action, project_id, app_id, environment_id, meta FROM audit_log WHERE action = ? ORDER BY at ASC, id ASC",
  )
    .bind(action)
    .all<TAuditRecord>();
  return results;
}

async function auditCount(action: string): Promise<number> {
  return await count("SELECT COUNT(*) AS n FROM audit_log WHERE action = ?", action);
}

async function latestAudit(action: string): Promise<TAuditRecord> {
  const rows = await auditRows(action);
  const row = rows[rows.length - 1];
  if (row === undefined) {
    throw new Error(`no audit row for ${action}`);
  }
  return row;
}

function metaOf(row: TAuditRecord): Record<string, unknown> {
  const meta: Record<string, unknown> = JSON.parse(row.meta ?? "null");
  return meta;
}

async function insertUser(
  role: TRole,
  options: { readonly claimed?: boolean; readonly email?: string; readonly name?: string } = {},
): Promise<TUser> {
  const id = uuid();
  const at = Date.now();
  const user: TUser = {
    id,
    email: options.email ?? `${id}@admin.test`,
    githubLogin: null,
    name: options.name ?? null,
    role,
    createdAt: at,
    updatedAt: at,
  };
  await db
    .insert(users)
    .values({ ...user, githubId: options.claimed === false ? null : `sub-${id}` });
  return user;
}

/** Email of a fixture that is known to have one. */
function emailOf(user: TUser): string {
  if (user.email === null) {
    throw new Error("expected a fixture with an email");
  }
  return user.email;
}

async function tokenFor(user: TUser): Promise<string> {
  return (await createSession(db, user.id)).token;
}

async function countFor(table: "sessions" | "scopes", userId: string): Promise<number> {
  return await count(`SELECT COUNT(*) AS n FROM ${table} WHERE user_id = ?`, userId);
}

async function insertEnvDoc(appId: string, environmentId: string): Promise<void> {
  await db.insert(envDocs).values({
    id: uuid(),
    appId,
    environmentId,
    revision: 1,
    updatedAt: Date.now(),
  });
}

// ---------------------------------------------------------------------------
// Fixtures: one owner, one admin, one user, one unclaimed slot
// ---------------------------------------------------------------------------

type TSeed = {
  readonly owner: TUser;
  readonly admin: TUser;
  readonly user: TUser;
  readonly unclaimed: TUser;
  readonly ownerToken: string;
  readonly adminToken: string;
  readonly userToken: string;
};

let seed: TSeed;

beforeAll(async () => {
  // The real owner email matches the test binding. The row is inserted directly
  // because this file mounts the routers, not the boot guard.
  const owner = await insertUser("owner", { email: "owner@test.dev", name: "Owner" });
  const admin = await insertUser("admin", { name: "Admin" });
  const user = await insertUser("user", { name: "User" });
  const unclaimed = await insertUser("user", { claimed: false });

  seed = {
    owner,
    admin,
    user,
    unclaimed,
    ownerToken: await tokenFor(owner),
    adminToken: await tokenFor(admin),
    userToken: await tokenFor(user),
  };
});

/**
 * Core admin operations through the HTTP surface, so project/app/env/scope
 * setup in other tests also walks the real handlers.
 */
async function createProject(name: string): Promise<TProject> {
  const response = await request("POST", "/api/v1/admin/projects", {
    token: seed.adminToken,
    body: { name },
  });
  expect(response.status).toBe(201);
  return ZProject.parse(await response.json());
}

async function createApp(projectId: string, name: string): Promise<TApp> {
  const response = await request("POST", `/api/v1/admin/projects/${projectId}/apps`, {
    token: seed.adminToken,
    body: { name },
  });
  expect(response.status).toBe(201);
  return ZApp.parse(await response.json());
}

async function createEnvironment(
  projectId: string,
  name: string,
  fileType: ".env" | ".dev.vars",
): Promise<TEnvironment> {
  const response = await request("POST", `/api/v1/admin/projects/${projectId}/environments`, {
    token: seed.adminToken,
    body: { name, fileType },
  });
  expect(response.status).toBe(201);
  return ZEnvironment.parse(await response.json());
}

async function putScope(input: TScopeSet): Promise<TScope> {
  const response = await request("PUT", "/api/v1/admin/scopes", {
    token: seed.adminToken,
    body: input,
  });
  expect(response.status).toBe(200);
  return ZScope.parse(await response.json());
}

async function insertAudit(options: {
  readonly at: number;
  readonly actorId: string;
  readonly projectId: string;
  readonly meta?: Record<string, unknown> | null;
}): Promise<void> {
  await env.DB.prepare(
    "INSERT INTO audit_log (id, at, actor_id, action, project_id, app_id, environment_id, meta, ip, user_agent) VALUES (?, ?, ?, ?, ?, NULL, NULL, ?, NULL, NULL)",
  )
    .bind(
      uuid(),
      options.at,
      options.actorId,
      "env.read",
      options.projectId,
      options.meta === undefined || options.meta === null ? null : JSON.stringify(options.meta),
    )
    .run();
}

async function insertAuditBatch(
  amount: number,
  projectId: string,
  startAt: number,
  actorId: string,
): Promise<void> {
  const statements = Array.from({ length: amount }, (_, index) =>
    env.DB.prepare(
      "INSERT INTO audit_log (id, at, actor_id, action, project_id, app_id, environment_id, meta, ip, user_agent) VALUES (?, ?, ?, ?, ?, NULL, NULL, ?, NULL, NULL)",
    ).bind(
      uuid(),
      startAt + index,
      actorId,
      "env.read",
      projectId,
      JSON.stringify({ revision: index + 1 }),
    ),
  );
  await env.DB.batch(statements);
}

// ---------------------------------------------------------------------------
// Authz: every admin route, every role
// ---------------------------------------------------------------------------

type TAdminRoute = {
  readonly method: TMethod;
  readonly path: string;
  readonly body?: unknown;
};

/** All admin routes with throwaway ids — the role gate answers before any lookup. */
function allAdminRoutes(): readonly TAdminRoute[] {
  const projectId = uuid();
  const appId = uuid();
  const environmentId = uuid();
  return [
    { method: "GET", path: "/api/v1/admin/slots" },
    { method: "POST", path: "/api/v1/admin/slots", body: { email: "route@admin.test" } },
    { method: "DELETE", path: `/api/v1/admin/slots/${uuid()}` },
    { method: "POST", path: `/api/v1/admin/slots/${uuid()}/reset` },
    { method: "GET", path: "/api/v1/admin/admins" },
    { method: "POST", path: "/api/v1/admin/admins", body: { userId: uuid() } },
    { method: "DELETE", path: `/api/v1/admin/admins/${uuid()}` },
    { method: "GET", path: "/api/v1/admin/projects" },
    { method: "POST", path: "/api/v1/admin/projects", body: { name: unique("route") } },
    { method: "DELETE", path: `/api/v1/admin/projects/${projectId}` },
    {
      method: "POST",
      path: `/api/v1/admin/projects/${projectId}/apps`,
      body: { name: "web" },
    },
    { method: "DELETE", path: `/api/v1/admin/projects/${projectId}/apps/${appId}` },
    {
      method: "POST",
      path: `/api/v1/admin/projects/${projectId}/environments`,
      body: { name: "dev", fileType: ".env" },
    },
    {
      method: "DELETE",
      path: `/api/v1/admin/projects/${projectId}/environments/${environmentId}`,
    },
    { method: "GET", path: "/api/v1/admin/scopes" },
    {
      method: "PUT",
      path: "/api/v1/admin/scopes",
      body: { userId: uuid(), projectId, canRead: true, canWrite: false, appIds: [] },
    },
    { method: "DELETE", path: `/api/v1/admin/scopes/${uuid()}` },
    { method: "GET", path: "/api/v1/admin/audit" },
  ];
}

describe("admin authz", () => {
  for (const route of allAdminRoutes()) {
    it(`rejects a plain user: ${route.method} ${route.path}`, async () => {
      const response = await request(route.method, route.path, {
        token: seed.userToken,
        body: route.body,
      });
      await expectErrorEnvelope(response, 403, "FORBIDDEN");
    });
  }

  const ownerOnlyRoutes: readonly TAdminRoute[] = [
    { method: "GET", path: "/api/v1/admin/admins" },
    { method: "POST", path: "/api/v1/admin/admins", body: { userId: uuid() } },
    { method: "DELETE", path: `/api/v1/admin/admins/${uuid()}` },
  ];

  for (const route of ownerOnlyRoutes) {
    it(`rejects an admin (owner-only): ${route.method} ${route.path}`, async () => {
      const response = await request(route.method, route.path, {
        token: seed.adminToken,
        body: route.body,
      });
      await expectErrorEnvelope(response, 403, "FORBIDDEN");
    });
  }

  it("rejects a request with no session", async () => {
    await expectErrorEnvelope(await request("GET", "/api/v1/admin/slots"), 401, "UNAUTHORIZED");
  });
});

// ---------------------------------------------------------------------------
// Core handlers — the phase-4 owner UI imports these directly
// ---------------------------------------------------------------------------

describe("core handlers", () => {
  it("slot handlers work without an audit context", async () => {
    const email = `${uuid()}@core.test`;

    const created = await createSlot(db, { email }, seed.admin);
    if (!created.ok) {
      throw new Error("expected createSlot to succeed");
    }
    expect(created.slot.email).toBe(email);
    expect(created.slot.name).toBeNull();

    const reset = await resetSlot(db, created.slot.id, seed.admin);
    expect(reset.ok).toBe(true);

    const deleted = await deleteSlot(db, created.slot.id, seed.admin);
    expect(deleted).toEqual({ ok: true });

    const again = await deleteSlot(db, created.slot.id, seed.admin);
    expect(again.ok).toBe(false);
  });

  it("creates a slot from a GitHub login", async () => {
    const created = await createSlot(db, { githubLogin: "octo-cat" }, seed.admin);
    if (!created.ok) {
      throw new Error("expected createSlot to succeed");
    }
    expect(created.slot).toMatchObject({
      email: null,
      githubLogin: "octo-cat",
      claimed: false,
    });

    const auditRow = await latestAudit("slot.created");
    expect(metaOf(auditRow)).toEqual({ login: "octo-cat" });

    const deleted = await deleteSlot(db, created.slot.id, seed.admin);
    expect(deleted).toEqual({ ok: true });
  });

  it("admin handlers work without an audit context", async () => {
    const target = await insertUser("user");

    const promoted = await createAdmin(db, { userId: target.id }, seed.owner);
    if (!promoted.ok) {
      throw new Error("expected createAdmin to succeed");
    }
    expect(promoted.user.role).toBe("admin");

    const demoted = await demoteAdmin(db, target.id, seed.owner);
    expect(demoted).toEqual({ ok: true });
  });
});

// ---------------------------------------------------------------------------
// Slots
// ---------------------------------------------------------------------------

describe("admin slots", () => {
  it("lists every user with its bound status", async () => {
    const response = await request("GET", "/api/v1/admin/slots", { token: seed.adminToken });
    expect(response.status).toBe(200);

    const body = ZSlotListResponse.parse(await response.json());
    const byId = new Map(body.slots.map((slot) => [slot.id, slot]));
    expect(byId.get(seed.owner.id)).toEqual({
      id: seed.owner.id,
      email: emailOf(seed.owner),
      githubLogin: null,
      name: "Owner",
      role: "owner",
      claimed: true,
      createdAt: seed.owner.createdAt,
    });
    expect(byId.get(seed.unclaimed.id)?.claimed).toBe(false);
    expect(byId.get(seed.user.id)?.role).toBe("user");
  });

  it("creates an unclaimed slot, normalizes the email and audits once", async () => {
    const before = await auditCount("slot.created");
    const response = await request("POST", "/api/v1/admin/slots", {
      token: seed.adminToken,
      body: { email: "New.Person@Admin.Test", name: "New Person" },
    });
    expect(response.status).toBe(201);

    const created = ZSlot.parse(await response.json());
    expect(created.email).toBe("new.person@admin.test");
    expect(created.githubLogin).toBeNull();
    expect(created.name).toBe("New Person");
    expect(created.role).toBe("user");
    expect(created.claimed).toBe(false);

    const row = await env.DB.prepare("SELECT role, github_id FROM users WHERE id = ?")
      .bind(created.id)
      .first<{ role: string; github_id: string | null }>();
    expect(row).toEqual({ role: "user", github_id: null });

    expect(await auditCount("slot.created")).toBe(before + 1);
    const auditRow = await latestAudit("slot.created");
    expect(auditRow.actor_id).toBe(seed.admin.id);
    expect(auditRow.project_id).toBeNull();
    expect(auditRow.app_id).toBeNull();
    expect(auditRow.environment_id).toBeNull();
    expect(metaOf(auditRow)).toEqual({ email: "new.person@admin.test" });
  });

  it("rejects an existing email with CONFLICT email_exists", async () => {
    const before = await auditCount("slot.created");
    const response = await request("POST", "/api/v1/admin/slots", {
      token: seed.adminToken,
      body: { email: emailOf(seed.user).toUpperCase() },
    });
    await expectErrorEnvelope(response, 409, "CONFLICT", { reason: "email_exists" });
    expect(await auditCount("slot.created")).toBe(before);
  });

  it("normalizes a GitHub login on create", async () => {
    const response = await request("POST", "/api/v1/admin/slots", {
      token: seed.adminToken,
      body: { githubLogin: "Octo-Cat" },
    });
    expect(response.status).toBe(201);

    const created = ZSlot.parse(await response.json());
    expect(created).toMatchObject({ email: null, githubLogin: "octo-cat", claimed: false });
  });

  it("rejects an invalid slot body", async () => {
    const response = await request("POST", "/api/v1/admin/slots", {
      token: seed.adminToken,
      body: { email: "not-an-email" },
    });
    await expectErrorEnvelope(response, 422, "VALIDATION");
  });

  it("deletes a slot with its sessions, scopes and scope_apps; audit rows stay", async () => {
    const victim = await insertUser("user");
    const victimToken = await tokenFor(victim);
    const project = await createProject(unique("slot-cascade"));
    const app = await createApp(project.id, "web");
    await putScope({
      userId: victim.id,
      projectId: project.id,
      canRead: true,
      canWrite: false,
      appIds: [app.id],
    });

    const scopeRow = await env.DB.prepare("SELECT id FROM scopes WHERE user_id = ?")
      .bind(victim.id)
      .first<{ id: string }>();
    if (scopeRow === null) {
      throw new Error("expected a scope row");
    }

    expect(await countFor("sessions", victim.id)).toBe(1);
    expect(await countFor("scopes", victim.id)).toBe(1);
    expect(
      await count("SELECT COUNT(*) AS n FROM scope_apps WHERE scope_id = ?", scopeRow.id),
    ).toBe(1);

    const auditTotal = await count("SELECT COUNT(*) AS n FROM audit_log");
    const before = await auditCount("slot.deleted");

    const response = await request("DELETE", `/api/v1/admin/slots/${victim.id}`, {
      token: seed.adminToken,
    });
    expect(response.status).toBe(200);
    expect(await response.json()).toEqual({ ok: true });

    expect(await count("SELECT COUNT(*) AS n FROM users WHERE id = ?", victim.id)).toBe(0);
    expect(await countFor("sessions", victim.id)).toBe(0);
    expect(await countFor("scopes", victim.id)).toBe(0);
    expect(
      await count("SELECT COUNT(*) AS n FROM scope_apps WHERE scope_id = ?", scopeRow.id),
    ).toBe(0);

    // Only the new slot.deleted row; every earlier audit row is kept.
    expect(await count("SELECT COUNT(*) AS n FROM audit_log")).toBe(auditTotal + 1);
    expect(await auditCount("slot.deleted")).toBe(before + 1);

    const auditRow = await latestAudit("slot.deleted");
    expect(auditRow.actor_id).toBe(seed.admin.id);
    expect(auditRow.project_id).toBeNull();
    expect(metaOf(auditRow)).toEqual({ email: victim.email });

    // Cascaded session: the deleted slot's token is dead.
    await expectErrorEnvelope(
      await request("GET", "/api/v1/admin/slots", { token: victimToken }),
      401,
      "UNAUTHORIZED",
    );
  });

  it("refuses to delete the owner row", async () => {
    const response = await request("DELETE", `/api/v1/admin/slots/${seed.owner.id}`, {
      token: seed.adminToken,
    });
    await expectErrorEnvelope(response, 403, "FORBIDDEN");
    expect(await count("SELECT COUNT(*) AS n FROM users WHERE id = ?", seed.owner.id)).toBe(1);
  });

  it("returns 404 for an unknown slot on delete", async () => {
    const response = await request("DELETE", `/api/v1/admin/slots/${uuid()}`, {
      token: seed.adminToken,
    });
    await expectErrorEnvelope(response, 404, "NOT_FOUND");
  });

  it("resets a claimed slot: unbinds the sub and revokes its sessions", async () => {
    const victim = await insertUser("user");
    const token = await tokenFor(victim);
    // Authenticated (403 from the role gate) proves the session is live.
    expect((await request("GET", "/api/v1/admin/projects", { token })).status).toBe(403);

    const before = await auditCount("slot.reset");
    const response = await request("POST", `/api/v1/admin/slots/${victim.id}/reset`, {
      token: seed.adminToken,
    });
    expect(response.status).toBe(200);

    const reset = ZUser.parse(await response.json());
    expect(reset.role).toBe("user");
    expect(
      await env.DB.prepare("SELECT github_id FROM users WHERE id = ?")
        .bind(victim.id)
        .first<{ github_id: string | null }>(),
    ).toEqual({ github_id: null });
    expect(await countFor("sessions", victim.id)).toBe(0);

    expect(await auditCount("slot.reset")).toBe(before + 1);
    const auditRow = await latestAudit("slot.reset");
    expect(auditRow.actor_id).toBe(seed.admin.id);
    expect(auditRow.project_id).toBeNull();
    expect(metaOf(auditRow)).toEqual({ email: victim.email });

    await expectErrorEnvelope(
      await request("GET", "/api/v1/admin/projects", { token }),
      401,
      "UNAUTHORIZED",
    );
  });

  it("refuses to reset the owner row", async () => {
    await expectErrorEnvelope(
      await request("POST", `/api/v1/admin/slots/${seed.owner.id}/reset`, {
        token: seed.adminToken,
      }),
      403,
      "FORBIDDEN",
    );
  });

  it("returns 404 for an unknown slot on reset", async () => {
    await expectErrorEnvelope(
      await request("POST", `/api/v1/admin/slots/${uuid()}/reset`, { token: seed.adminToken }),
      404,
      "NOT_FOUND",
    );
  });
});

// ---------------------------------------------------------------------------
// Admins (owner only)
// ---------------------------------------------------------------------------

describe("admin admins", () => {
  it("lists the owner and admins only", async () => {
    const response = await request("GET", "/api/v1/admin/admins", { token: seed.ownerToken });
    expect(response.status).toBe(200);

    const admins = ZAdminListResponse.parse(await response.json());
    const roles = admins.admins.map((admin) => admin.role);
    expect(roles).toContain("owner");
    expect(roles).toContain("admin");
    const ids = admins.admins.map((admin) => admin.id);
    expect(ids).toContain(seed.owner.id);
    expect(ids).not.toContain(seed.user.id);
  });

  it("promotes a claimed user to admin and audits once", async () => {
    const target = await insertUser("user");
    const targetToken = await tokenFor(target);
    const before = await auditCount("admin.created");

    const response = await request("POST", "/api/v1/admin/admins", {
      token: seed.ownerToken,
      body: { userId: target.id },
    });
    expect(response.status).toBe(201);

    const promoted = ZUser.parse(await response.json());
    expect(promoted.role).toBe("admin");
    expect(
      await env.DB.prepare("SELECT role FROM users WHERE id = ?")
        .bind(target.id)
        .first<{ role: string }>(),
    ).toEqual({ role: "admin" });

    expect(await auditCount("admin.created")).toBe(before + 1);
    const auditRow = await latestAudit("admin.created");
    expect(auditRow.actor_id).toBe(seed.owner.id);
    expect(auditRow.project_id).toBeNull();
    expect(auditRow.app_id).toBeNull();
    expect(auditRow.environment_id).toBeNull();
    expect(metaOf(auditRow)).toEqual({
      targetUserId: target.id,
      targetEmail: target.email,
    });

    // Promotion does not revoke sessions; the new admin keeps working.
    expect((await request("GET", "/api/v1/admin/projects", { token: targetToken })).status).toBe(
      200,
    );
  });

  const notClaimable: readonly (readonly [string, () => string])[] = [
    ["an unclaimed slot", () => seed.unclaimed.id],
    ["an unknown user", () => uuid()],
    ["an existing admin", () => seed.admin.id],
    ["the owner", () => seed.owner.id],
  ];

  for (const [label, userId] of notClaimable) {
    it(`refuses to promote ${label} with not_claimable`, async () => {
      const before = await auditCount("admin.created");
      const response = await request("POST", "/api/v1/admin/admins", {
        token: seed.ownerToken,
        body: { userId: userId() },
      });
      await expectErrorEnvelope(response, 422, "VALIDATION", { reason: "not_claimable" });
      expect(await auditCount("admin.created")).toBe(before);
    });
  }

  it("rejects an invalid promote body", async () => {
    await expectErrorEnvelope(
      await request("POST", "/api/v1/admin/admins", {
        token: seed.ownerToken,
        body: { userId: "not-a-uuid" },
      }),
      422,
      "VALIDATION",
    );
  });

  it("demotes an admin: role user, sessions revoked, scopes kept", async () => {
    const target = await insertUser("admin");
    const token = await tokenFor(target);
    const project = await createProject(unique("demote"));
    await db.insert(scopes).values({
      id: uuid(),
      userId: target.id,
      projectId: project.id,
      canRead: true,
      canWrite: true,
      createdAt: Date.now(),
      updatedAt: Date.now(),
    });

    const before = await auditCount("admin.demoted");
    const response = await request("DELETE", `/api/v1/admin/admins/${target.id}`, {
      token: seed.ownerToken,
    });
    expect(response.status).toBe(200);
    expect(await response.json()).toEqual({ ok: true });

    expect(
      await env.DB.prepare("SELECT role FROM users WHERE id = ?")
        .bind(target.id)
        .first<{ role: string }>(),
    ).toEqual({ role: "user" });
    expect(await countFor("sessions", target.id)).toBe(0);
    expect(await countFor("scopes", target.id)).toBe(1);

    expect(await auditCount("admin.demoted")).toBe(before + 1);
    const auditRow = await latestAudit("admin.demoted");
    expect(auditRow.actor_id).toBe(seed.owner.id);
    expect(auditRow.project_id).toBeNull();
    expect(metaOf(auditRow)).toEqual({
      targetUserId: target.id,
      targetEmail: target.email,
    });

    // The demoted admin's session is dead.
    await expectErrorEnvelope(
      await request("GET", "/api/v1/admin/projects", { token }),
      401,
      "UNAUTHORIZED",
    );
  });

  it("refuses to demote the owner row", async () => {
    await expectErrorEnvelope(
      await request("DELETE", `/api/v1/admin/admins/${seed.owner.id}`, { token: seed.ownerToken }),
      403,
      "FORBIDDEN",
    );
  });

  it("returns 404 for an unknown admin or a plain user", async () => {
    await expectErrorEnvelope(
      await request("DELETE", `/api/v1/admin/admins/${uuid()}`, { token: seed.ownerToken }),
      404,
      "NOT_FOUND",
    );
    await expectErrorEnvelope(
      await request("DELETE", `/api/v1/admin/admins/${seed.user.id}`, { token: seed.ownerToken }),
      404,
      "NOT_FOUND",
    );
  });
});

// ---------------------------------------------------------------------------
// Projects, apps, environments
// ---------------------------------------------------------------------------

describe("admin projects", () => {
  it("creates a project and audits once", async () => {
    const name = unique("proj");
    const before = await auditCount("project.created");

    const project = await createProject(name);

    expect(await auditCount("project.created")).toBe(before + 1);
    const auditRow = await latestAudit("project.created");
    expect(auditRow.actor_id).toBe(seed.admin.id);
    expect(auditRow.project_id).toBe(project.id);
    expect(auditRow.app_id).toBeNull();
    expect(auditRow.environment_id).toBeNull();
    expect(metaOf(auditRow)).toEqual({ projectName: name });
  });

  it("rejects a duplicate project name", async () => {
    const project = await createProject(unique("dup-proj"));
    const response = await request("POST", "/api/v1/admin/projects", {
      token: seed.adminToken,
      body: { name: project.name },
    });
    await expectErrorEnvelope(response, 409, "CONFLICT", { reason: "name_exists" });
  });

  it("rejects an empty project name", async () => {
    const response = await request("POST", "/api/v1/admin/projects", {
      token: seed.adminToken,
      body: { name: "" },
    });
    await expectErrorEnvelope(response, 422, "VALIDATION");
  });

  it("returns 404 for an unknown project on delete", async () => {
    await expectErrorEnvelope(
      await request("DELETE", `/api/v1/admin/projects/${uuid()}`, { token: seed.adminToken }),
      404,
      "NOT_FOUND",
    );
  });

  it("lists projects", async () => {
    const project = await createProject(unique("list-proj"));
    const response = await request("GET", "/api/v1/admin/projects", {
      token: seed.adminToken,
    });
    expect(response.status).toBe(200);

    const body = ZProjectListResponse.parse(await response.json());
    expect(body.projects.map((row) => row.id)).toContain(project.id);
  });

  it("creates apps, rejects duplicates per project and allows the same name elsewhere", async () => {
    const project = await createProject(unique("apps"));
    const other = await createProject(unique("apps-other"));
    const before = await auditCount("app.created");

    const app = await createApp(project.id, "web");
    expect(app.projectId).toBe(project.id);

    expect(await auditCount("app.created")).toBe(before + 1);
    const auditRow = await latestAudit("app.created");
    expect(auditRow.project_id).toBe(project.id);
    expect(auditRow.app_id).toBe(app.id);
    expect(auditRow.environment_id).toBeNull();
    expect(metaOf(auditRow)).toEqual({ projectId: project.id, appName: "web" });

    await expectErrorEnvelope(
      await request("POST", `/api/v1/admin/projects/${project.id}/apps`, {
        token: seed.adminToken,
        body: { name: "web" },
      }),
      409,
      "CONFLICT",
      { reason: "name_exists" },
    );

    const otherApp = await createApp(other.id, "web");
    expect(otherApp.id).not.toBe(app.id);

    await expectErrorEnvelope(
      await request("POST", `/api/v1/admin/projects/${uuid()}/apps`, {
        token: seed.adminToken,
        body: { name: "orphan" },
      }),
      404,
      "NOT_FOUND",
    );
  });

  it("rejects an invalid app body", async () => {
    const project = await createProject(unique("apps-invalid"));
    await expectErrorEnvelope(
      await request("POST", `/api/v1/admin/projects/${project.id}/apps`, {
        token: seed.adminToken,
        body: { name: "" },
      }),
      422,
      "VALIDATION",
    );
  });

  it("creates environments and rejects duplicates and invalid input", async () => {
    const project = await createProject(unique("envs"));
    const before = await auditCount("environment.created");

    const environment = await createEnvironment(project.id, "dev", ".dev.vars");
    expect(environment.fileType).toBe(".dev.vars");

    expect(await auditCount("environment.created")).toBe(before + 1);
    const auditRow = await latestAudit("environment.created");
    expect(auditRow.project_id).toBe(project.id);
    expect(auditRow.app_id).toBeNull();
    expect(auditRow.environment_id).toBe(environment.id);
    expect(metaOf(auditRow)).toEqual({
      projectId: project.id,
      envName: "dev",
      fileType: ".dev.vars",
    });

    await expectErrorEnvelope(
      await request("POST", `/api/v1/admin/projects/${project.id}/environments`, {
        token: seed.adminToken,
        body: { name: "dev", fileType: ".env" },
      }),
      409,
      "CONFLICT",
      { reason: "name_exists" },
    );

    await expectErrorEnvelope(
      await request("POST", `/api/v1/admin/projects/${project.id}/environments`, {
        token: seed.adminToken,
        body: { name: "DEV", fileType: ".env" },
      }),
      422,
      "VALIDATION",
    );

    await expectErrorEnvelope(
      await request("POST", `/api/v1/admin/projects/${project.id}/environments`, {
        token: seed.adminToken,
        body: { name: "prod", fileType: ".txt" },
      }),
      422,
      "VALIDATION",
    );

    await expectErrorEnvelope(
      await request("POST", `/api/v1/admin/projects/${uuid()}/environments`, {
        token: seed.adminToken,
        body: { name: "prod", fileType: ".env" },
      }),
      404,
      "NOT_FOUND",
    );
  });

  it("deletes an app with its env_docs and scope_apps", async () => {
    const project = await createProject(unique("app-del"));
    const app = await createApp(project.id, "web");
    const environment = await createEnvironment(project.id, "dev", ".env");
    await insertEnvDoc(app.id, environment.id);

    const scoped = await insertUser("user");
    await putScope({
      userId: scoped.id,
      projectId: project.id,
      canRead: true,
      canWrite: true,
      appIds: [app.id],
    });

    expect(await count("SELECT COUNT(*) AS n FROM env_docs WHERE app_id = ?", app.id)).toBe(1);
    expect(await count("SELECT COUNT(*) AS n FROM scope_apps WHERE app_id = ?", app.id)).toBe(1);

    // Parent/app mismatch is refused before any delete.
    const otherProject = await createProject(unique("app-del-other"));
    await expectErrorEnvelope(
      await request("DELETE", `/api/v1/admin/projects/${otherProject.id}/apps/${app.id}`, {
        token: seed.adminToken,
      }),
      404,
      "NOT_FOUND",
    );

    const before = await auditCount("app.deleted");
    const response = await request(
      "DELETE",
      `/api/v1/admin/projects/${project.id}/apps/${app.id}`,
      {
        token: seed.adminToken,
      },
    );
    expect(response.status).toBe(200);
    expect(await response.json()).toEqual({ ok: true });

    expect(await count("SELECT COUNT(*) AS n FROM apps WHERE id = ?", app.id)).toBe(0);
    expect(await count("SELECT COUNT(*) AS n FROM env_docs WHERE app_id = ?", app.id)).toBe(0);
    expect(await count("SELECT COUNT(*) AS n FROM scope_apps WHERE app_id = ?", app.id)).toBe(0);
    // The scope row itself survives an app delete.
    expect(await count("SELECT COUNT(*) AS n FROM scopes WHERE project_id = ?", project.id)).toBe(
      1,
    );

    expect(await auditCount("app.deleted")).toBe(before + 1);
    const auditRow = await latestAudit("app.deleted");
    expect(auditRow.actor_id).toBe(seed.admin.id);
    expect(auditRow.project_id).toBe(project.id);
    expect(auditRow.app_id).toBe(app.id);
    expect(auditRow.environment_id).toBeNull();
    expect(metaOf(auditRow)).toEqual({ projectId: project.id, appName: "web" });
  });

  it("deletes an environment with its env_docs", async () => {
    const project = await createProject(unique("env-del"));
    const app = await createApp(project.id, "web");
    const environment = await createEnvironment(project.id, "dev", ".env");
    await insertEnvDoc(app.id, environment.id);

    const otherProject = await createProject(unique("env-del-other"));
    await expectErrorEnvelope(
      await request(
        "DELETE",
        `/api/v1/admin/projects/${otherProject.id}/environments/${environment.id}`,
        { token: seed.adminToken },
      ),
      404,
      "NOT_FOUND",
    );

    const before = await auditCount("environment.deleted");
    const response = await request(
      "DELETE",
      `/api/v1/admin/projects/${project.id}/environments/${environment.id}`,
      { token: seed.adminToken },
    );
    expect(response.status).toBe(200);
    expect(await response.json()).toEqual({ ok: true });

    expect(await count("SELECT COUNT(*) AS n FROM environments WHERE id = ?", environment.id)).toBe(
      0,
    );
    expect(
      await count("SELECT COUNT(*) AS n FROM env_docs WHERE environment_id = ?", environment.id),
    ).toBe(0);

    expect(await auditCount("environment.deleted")).toBe(before + 1);
    const auditRow = await latestAudit("environment.deleted");
    expect(auditRow.actor_id).toBe(seed.admin.id);
    expect(auditRow.project_id).toBe(project.id);
    expect(auditRow.app_id).toBeNull();
    expect(auditRow.environment_id).toBe(environment.id);
    expect(metaOf(auditRow)).toEqual({ projectId: project.id, envName: "dev" });
  });

  it("deletes a project with its whole tree and keeps audit rows", async () => {
    const project = await createProject(unique("proj-del"));
    const app = await createApp(project.id, "web");
    const environment = await createEnvironment(project.id, "dev", ".env");
    await insertEnvDoc(app.id, environment.id);

    const scoped = await insertUser("user");
    const scope = await putScope({
      userId: scoped.id,
      projectId: project.id,
      canRead: true,
      canWrite: true,
      appIds: [app.id],
    });

    const bystander = await createProject(unique("proj-del-other"));
    const bystanderApp = await createApp(bystander.id, "api");

    const auditTotal = await count("SELECT COUNT(*) AS n FROM audit_log");
    const before = await auditCount("project.deleted");

    const response = await request("DELETE", `/api/v1/admin/projects/${project.id}`, {
      token: seed.adminToken,
    });
    expect(response.status).toBe(200);
    expect(await response.json()).toEqual({ ok: true });

    expect(await count("SELECT COUNT(*) AS n FROM projects WHERE id = ?", project.id)).toBe(0);
    expect(await count("SELECT COUNT(*) AS n FROM apps WHERE project_id = ?", project.id)).toBe(0);
    expect(
      await count("SELECT COUNT(*) AS n FROM environments WHERE project_id = ?", project.id),
    ).toBe(0);
    expect(await count("SELECT COUNT(*) AS n FROM env_docs WHERE app_id = ?", app.id)).toBe(0);
    expect(await count("SELECT COUNT(*) AS n FROM scopes WHERE project_id = ?", project.id)).toBe(
      0,
    );
    expect(await count("SELECT COUNT(*) AS n FROM scope_apps WHERE scope_id = ?", scope.id)).toBe(
      0,
    );

    // Children were cascaded without their own audit rows; only project.deleted was added.
    expect(await count("SELECT COUNT(*) AS n FROM audit_log")).toBe(auditTotal + 1);
    expect(await auditCount("project.deleted")).toBe(before + 1);
    const auditRow = await latestAudit("project.deleted");
    expect(auditRow.actor_id).toBe(seed.admin.id);
    expect(auditRow.project_id).toBe(project.id);
    expect(metaOf(auditRow)).toEqual({ projectName: project.name });

    // The bystander project is untouched.
    expect(await count("SELECT COUNT(*) AS n FROM projects WHERE id = ?", bystander.id)).toBe(1);
    expect(await count("SELECT COUNT(*) AS n FROM apps WHERE id = ?", bystanderApp.id)).toBe(1);
  });
});

// ---------------------------------------------------------------------------
// Scopes
// ---------------------------------------------------------------------------

describe("admin scopes", () => {
  it("sets a scope, expands it with names and audits once", async () => {
    const target = await insertUser("user");
    const project = await createProject(unique("scope-set"));
    const before = await auditCount("scope.set");

    const scope = await putScope({
      userId: target.id,
      projectId: project.id,
      canRead: true,
      canWrite: false,
      appIds: [],
    });
    expect(scope).toMatchObject({
      userId: target.id,
      projectId: project.id,
      canRead: true,
      canWrite: false,
      appIds: [],
    });

    expect(await auditCount("scope.set")).toBe(before + 1);
    const auditRow = await latestAudit("scope.set");
    expect(auditRow.actor_id).toBe(seed.admin.id);
    expect(auditRow.project_id).toBeNull();
    expect(auditRow.app_id).toBeNull();
    expect(auditRow.environment_id).toBeNull();
    expect(metaOf(auditRow)).toEqual({
      projectId: project.id,
      targetUserId: target.id,
      targetEmail: target.email,
      canRead: true,
      canWrite: false,
      appIds: [],
    });

    const byUser = ZScopeListResponse.parse(
      await (
        await request("GET", `/api/v1/admin/scopes?userId=${target.id}`, {
          token: seed.adminToken,
        })
      ).json(),
    );
    expect(byUser.scopes).toHaveLength(1);
    expect(byUser.scopes[0]).toMatchObject({
      id: scope.id,
      userEmail: target.email,
      projectName: project.name,
      appIds: [],
    });

    const byProject = ZScopeListResponse.parse(
      await (
        await request("GET", `/api/v1/admin/scopes?projectId=${project.id}`, {
          token: seed.adminToken,
        })
      ).json(),
    );
    expect(byProject.scopes.map((row) => row.id)).toContain(scope.id);

    const all = ZScopeListResponse.parse(
      await (await request("GET", "/api/v1/admin/scopes", { token: seed.adminToken })).json(),
    );
    expect(all.scopes.map((row) => row.id)).toContain(scope.id);

    // Empty query values mean "no filter".
    const unfiltered = await request("GET", "/api/v1/admin/scopes?userId=", {
      token: seed.adminToken,
    });
    expect(unfiltered.status).toBe(200);

    // A filter that matches nothing is an empty list, not an error.
    const missing = ZScopeListResponse.parse(
      await (
        await request("GET", `/api/v1/admin/scopes?userId=${uuid()}`, {
          token: seed.adminToken,
        })
      ).json(),
    );
    expect(missing.scopes).toEqual([]);
  });

  it("lists every app link of a scope", async () => {
    const target = await insertUser("user");
    const project = await createProject(unique("scope-multi"));
    const one = await createApp(project.id, "one");
    const two = await createApp(project.id, "two");

    await putScope({
      userId: target.id,
      projectId: project.id,
      canRead: true,
      canWrite: false,
      appIds: [one.id, two.id],
    });

    const body = ZScopeListResponse.parse(
      await (
        await request("GET", `/api/v1/admin/scopes?userId=${target.id}`, {
          token: seed.adminToken,
        })
      ).json(),
    );
    expect(body.scopes).toHaveLength(1);
    expect([...(body.scopes[0]?.appIds ?? [])].sort()).toEqual([one.id, two.id].sort());
  });

  it("upserts the (user, project) scope and replaces the app set", async () => {
    const target = await insertUser("user");
    const project = await createProject(unique("scope-upsert"));
    const appOne = await createApp(project.id, "one");
    const appTwo = await createApp(project.id, "two");

    const first = await putScope({
      userId: target.id,
      projectId: project.id,
      canRead: true,
      canWrite: false,
      appIds: [appOne.id],
    });
    expect(await count("SELECT COUNT(*) AS n FROM scope_apps WHERE scope_id = ?", first.id)).toBe(
      1,
    );

    const second = await putScope({
      userId: target.id,
      projectId: project.id,
      canRead: true,
      canWrite: true,
      appIds: [appTwo.id],
    });

    expect(second.id).toBe(first.id);
    expect(second.canWrite).toBe(true);
    expect(second.appIds).toEqual([appTwo.id]);
    expect(
      await count(
        "SELECT COUNT(*) AS n FROM scopes WHERE user_id = ? AND project_id = ?",
        target.id,
        project.id,
      ),
    ).toBe(1);
    expect(await count("SELECT COUNT(*) AS n FROM scope_apps WHERE scope_id = ?", first.id)).toBe(
      1,
    );
    expect(
      await count(
        "SELECT COUNT(*) AS n FROM scope_apps WHERE scope_id = ? AND app_id = ?",
        first.id,
        appTwo.id,
      ),
    ).toBe(1);
  });

  it("deduplicates repeated app ids", async () => {
    const target = await insertUser("user");
    const project = await createProject(unique("scope-dupe"));
    const app = await createApp(project.id, "web");

    const scope = await putScope({
      userId: target.id,
      projectId: project.id,
      canRead: true,
      canWrite: false,
      appIds: [app.id, app.id],
    });
    expect(scope.appIds).toEqual([app.id]);
    expect(await count("SELECT COUNT(*) AS n FROM scope_apps WHERE scope_id = ?", scope.id)).toBe(
      1,
    );
  });

  it("rejects an app id that belongs to another project", async () => {
    const target = await insertUser("user");
    const project = await createProject(unique("scope-app"));
    const other = await createProject(unique("scope-app-other"));
    const otherApp = await createApp(other.id, "api");

    await expectErrorEnvelope(
      await request("PUT", "/api/v1/admin/scopes", {
        token: seed.adminToken,
        body: {
          userId: target.id,
          projectId: project.id,
          canRead: true,
          canWrite: false,
          appIds: [otherApp.id],
        },
      }),
      422,
      "VALIDATION",
      { reason: "app_not_in_project" },
    );
    expect(await count("SELECT COUNT(*) AS n FROM scopes WHERE user_id = ?", target.id)).toBe(0);
  });

  const notScopable: readonly (readonly [string, () => string])[] = [
    ["an admin", () => seed.admin.id],
    ["the owner", () => seed.owner.id],
    ["an unknown user", () => uuid()],
  ];

  for (const [label, userId] of notScopable) {
    it(`refuses to scope ${label}`, async () => {
      const project = await createProject(unique("scope-refuse"));
      await expectErrorEnvelope(
        await request("PUT", "/api/v1/admin/scopes", {
          token: seed.adminToken,
          body: {
            userId: userId(),
            projectId: project.id,
            canRead: true,
            canWrite: false,
            appIds: [],
          },
        }),
        422,
        "VALIDATION",
        { reason: "not_scopable" },
      );
    });
  }

  it("rejects an unknown project", async () => {
    const target = await insertUser("user");
    await expectErrorEnvelope(
      await request("PUT", "/api/v1/admin/scopes", {
        token: seed.adminToken,
        body: {
          userId: target.id,
          projectId: uuid(),
          canRead: true,
          canWrite: false,
          appIds: [],
        },
      }),
      404,
      "NOT_FOUND",
    );
  });

  it("rejects malformed scope bodies and queries", async () => {
    const target = await insertUser("user");
    const project = await createProject(unique("scope-invalid"));

    await expectErrorEnvelope(
      await request("PUT", "/api/v1/admin/scopes", {
        token: seed.adminToken,
        body: {
          userId: target.id,
          projectId: project.id,
          canRead: "yes",
          canWrite: false,
          appIds: [],
        },
      }),
      422,
      "VALIDATION",
    );

    await expectErrorEnvelope(
      await request("GET", "/api/v1/admin/scopes?userId=not-a-uuid", {
        token: seed.adminToken,
      }),
      422,
      "VALIDATION",
    );
  });

  it("deletes a scope with its app links", async () => {
    const target = await insertUser("user");
    const project = await createProject(unique("scope-del"));
    const app = await createApp(project.id, "web");
    const scope = await putScope({
      userId: target.id,
      projectId: project.id,
      canRead: true,
      canWrite: false,
      appIds: [app.id],
    });

    const before = await auditCount("scope.deleted");
    const response = await request("DELETE", `/api/v1/admin/scopes/${scope.id}`, {
      token: seed.adminToken,
    });
    expect(response.status).toBe(200);
    expect(await response.json()).toEqual({ ok: true });

    expect(await count("SELECT COUNT(*) AS n FROM scopes WHERE id = ?", scope.id)).toBe(0);
    expect(await count("SELECT COUNT(*) AS n FROM scope_apps WHERE scope_id = ?", scope.id)).toBe(
      0,
    );

    expect(await auditCount("scope.deleted")).toBe(before + 1);
    const auditRow = await latestAudit("scope.deleted");
    expect(auditRow.actor_id).toBe(seed.admin.id);
    expect(auditRow.project_id).toBeNull();
    expect(metaOf(auditRow)).toEqual({
      projectId: project.id,
      targetUserId: target.id,
      targetEmail: target.email,
    });

    await expectErrorEnvelope(
      await request("DELETE", `/api/v1/admin/scopes/${uuid()}`, { token: seed.adminToken }),
      404,
      "NOT_FOUND",
    );
  });
});

// ---------------------------------------------------------------------------
// Audit
// ---------------------------------------------------------------------------

describe("admin audit", () => {
  it("returns newest first with actorEmail resolved through the users join", async () => {
    const projectId = uuid();
    const t0 = 1_700_000_000_000;
    await insertAudit({ at: t0, actorId: seed.user.id, projectId, meta: { revision: 1 } });
    await insertAudit({ at: t0 + 1000, actorId: seed.user.id, projectId, meta: { revision: 2 } });
    // Unknown actor: the row outlives the user, so the join yields null.
    await insertAudit({ at: t0 + 2000, actorId: uuid(), projectId, meta: { revision: 3 } });

    const response = await request("GET", `/api/v1/admin/audit?projectId=${projectId}`, {
      token: seed.adminToken,
    });
    expect(response.status).toBe(200);

    const body = ZAuditListResponse.parse(await response.json());
    expect(body.events.map((event) => event.at)).toEqual([t0 + 2000, t0 + 1000, t0]);
    expect(body.events[0]?.actorEmail).toBeNull();
    expect(body.events[1]?.actorEmail).toBe(emailOf(seed.user));
    expect(body.events[1]?.meta).toEqual({ revision: 2 });
    expect(body.events[1]?.projectId).toBe(projectId);
    expect(body.nextOffset).toBeNull();
  });

  it("filters by since", async () => {
    const projectId = uuid();
    const t0 = 1_700_100_000_000;
    await insertAudit({ at: t0, actorId: seed.admin.id, projectId });
    await insertAudit({ at: t0 + 1000, actorId: seed.admin.id, projectId });
    await insertAudit({ at: t0 + 2000, actorId: seed.admin.id, projectId });

    const body = ZAuditListResponse.parse(
      await (
        await request("GET", `/api/v1/admin/audit?projectId=${projectId}&since=${t0 + 1000}`, {
          token: seed.adminToken,
        })
      ).json(),
    );
    expect(body.events.map((event) => event.at)).toEqual([t0 + 2000, t0 + 1000]);
  });

  it("filters by actorId", async () => {
    const projectId = uuid();
    const t0 = 1_700_200_000_000;
    await insertAudit({ at: t0, actorId: seed.admin.id, projectId });
    await insertAudit({ at: t0 + 1000, actorId: seed.user.id, projectId });

    const body = ZAuditListResponse.parse(
      await (
        await request(
          "GET",
          `/api/v1/admin/audit?projectId=${projectId}&actorId=${seed.admin.id}`,
          { token: seed.adminToken },
        )
      ).json(),
    );
    expect(body.events).toHaveLength(1);
    expect(body.events[0]?.actorEmail).toBe(seed.admin.email);
  });

  it("defaults the limit to 50 and paginates with offset", async () => {
    const projectId = uuid();
    const t0 = 1_700_300_000_000;
    await insertAuditBatch(55, projectId, t0, seed.admin.id);

    const first = ZAuditListResponse.parse(
      await (
        await request("GET", `/api/v1/admin/audit?projectId=${projectId}`, {
          token: seed.adminToken,
        })
      ).json(),
    );
    expect(first.events).toHaveLength(50);
    expect(first.events[0]?.at).toBe(t0 + 54);
    expect(first.nextOffset).toBe(50);

    const second = ZAuditListResponse.parse(
      await (
        await request("GET", `/api/v1/admin/audit?projectId=${projectId}&offset=50`, {
          token: seed.adminToken,
        })
      ).json(),
    );
    expect(second.events).toHaveLength(5);
    expect(second.events[0]?.at).toBe(t0 + 4);
    expect(second.nextOffset).toBeNull();
  });

  it("clamps the limit to 200", async () => {
    const projectId = uuid();
    const t0 = 1_700_400_000_000;
    await insertAuditBatch(205, projectId, t0, seed.admin.id);

    const body = ZAuditListResponse.parse(
      await (
        await request("GET", `/api/v1/admin/audit?projectId=${projectId}&limit=201`, {
          token: seed.adminToken,
        })
      ).json(),
    );
    expect(body.events).toHaveLength(200);
    expect(body.events[0]?.at).toBe(t0 + 204);
    expect(body.nextOffset).toBe(200);
  });

  it("rejects invalid query values", async () => {
    await expectErrorEnvelope(
      await request("GET", "/api/v1/admin/audit?offset=-1", { token: seed.adminToken }),
      422,
      "VALIDATION",
    );
    await expectErrorEnvelope(
      await request("GET", "/api/v1/admin/audit?since=nope", { token: seed.adminToken }),
      422,
      "VALIDATION",
    );
  });

  it("ignores empty filter values", async () => {
    const response = await request("GET", "/api/v1/admin/audit?projectId=&actorId=", {
      token: seed.adminToken,
    });
    expect(response.status).toBe(200);
  });

  it("records the client ip and user agent", async () => {
    const email = `${uuid()}@ip.test`;
    const response = await app.request(
      `${BASE}/api/v1/admin/slots`,
      {
        method: "POST",
        headers: {
          Authorization: `Bearer ${seed.adminToken}`,
          "Content-Type": "application/json",
          "CF-Connecting-IP": "203.0.113.7",
          "User-Agent": "coon-test-agent",
        },
        body: JSON.stringify({ email }),
      },
      { DB: env.DB },
    );
    expect(response.status).toBe(201);

    const row = await env.DB.prepare(
      "SELECT ip, user_agent FROM audit_log WHERE action = 'slot.created' AND meta = ?",
    )
      .bind(JSON.stringify({ email }))
      .first<{ ip: string | null; user_agent: string | null }>();
    expect(row).toEqual({ ip: "203.0.113.7", user_agent: "coon-test-agent" });
  });
});
