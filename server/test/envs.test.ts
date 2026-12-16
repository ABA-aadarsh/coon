import { applyD1Migrations, env } from "cloudflare:test";
import { Hono } from "hono";
import { beforeAll, describe, expect, it } from "vitest";
import { z } from "zod";
import { getClient } from "../src/db/client";
import { apps, envDocs, environments, projects, scopeApps, scopes, users } from "../src/db/schema";
import { initCrypto } from "../src/lib/crypto";
import { type TErrorCode, ZErrorEnvelope } from "../src/lib/errors";
import { create } from "../src/lib/sessions";
import type { HonoAppEnv } from "../src/middleware/auth";
import {
  envsRouter,
  ZEnvReadResponse,
  ZEnvWriteResponse,
  ZProjectsResponse,
} from "../src/routes/envs";
import type { TApp, TEnvironment, TFileType, TProject, TRole, TUser } from "../src/types";

/**
 * Env access integration matrix (plans/12-server-testing.md): scope decisions,
 * CAS writes, validation, audit rows and encryption at rest, all against the
 * real D1 schema and the real crypto/session libs. `Cloudflare.Env` with
 * `DB`/`TEST_MIGRATIONS` is declared in `test/bootstrap.test.ts`.
 */

/** Same fixed test key as `vitest.config.ts` (base64 of 32 ASCII bytes). */
const MASTER_KEY = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=";

const BASE = "https://coon.test";

beforeAll(async () => {
  await applyD1Migrations(env.DB, env.TEST_MIGRATIONS);
  // The master key lives in module state; env routes need it to encrypt/decrypt.
  await initCrypto(MASTER_KEY);
});

const db = getClient(env.DB);

const app = new Hono<HonoAppEnv>();

app.route("/", envsRouter());

/** Body shapes the route owns, mirrored here so the tests assert the wire contract. */
const ZFieldError = z.object({ path: z.string(), message: z.string() });

const ZValidationBody = z.object({
  error: z.object({
    code: z.literal("VALIDATION"),
    message: z.string(),
    details: z.array(ZFieldError),
  }),
});

const ZConflictBody = z.object({
  error: z.object({
    code: z.literal("CONFLICT"),
    message: z.string(),
    details: z.object({ currentRevision: z.number().int() }),
  }),
});

let nameSeq = 0;

/** Unique, schema-legal names without depending on test order. */
function uniqueName(prefix: string): string {
  nameSeq += 1;
  return `${prefix}-${nameSeq}`;
}

type TTestUser = { readonly user: TUser; readonly token: string };

type TTarget = {
  readonly projectId: string;
  readonly appId: string;
  readonly environmentId: string;
};

type TScopeSet = {
  readonly canRead: boolean;
  readonly canWrite: boolean;
  readonly appIds?: readonly string[];
};

async function insertUser(role: TRole): Promise<TTestUser> {
  const id = crypto.randomUUID();
  const at = Date.now();
  const user: TUser = {
    id,
    email: `${id}@envs.test`,
    githubLogin: null,
    name: null,
    role,
    createdAt: at,
    updatedAt: at,
  };
  await db.insert(users).values({ ...user, githubId: null });
  const session = await create(db, id);
  return { user, token: session.token };
}

async function insertProject(createdBy: string): Promise<TProject> {
  const at = Date.now();
  const project: TProject = {
    id: crypto.randomUUID(),
    name: uniqueName("project"),
    createdAt: at,
    updatedAt: at,
  };
  await db.insert(projects).values({ ...project, createdBy });
  return project;
}

async function insertApp(projectId: string): Promise<TApp> {
  const at = Date.now();
  const app: TApp = {
    id: crypto.randomUUID(),
    projectId,
    name: uniqueName("app"),
    createdAt: at,
    updatedAt: at,
  };
  await db.insert(apps).values(app);
  return app;
}

async function insertEnvironment(projectId: string, fileType: TFileType): Promise<TEnvironment> {
  const at = Date.now();
  const environment: TEnvironment = {
    id: crypto.randomUUID(),
    projectId,
    name: uniqueName("dev"),
    fileType,
    createdAt: at,
    updatedAt: at,
  };
  await db.insert(environments).values(environment);
  return environment;
}

async function insertTarget(projectId: string, fileType: TFileType = ".env"): Promise<TTarget> {
  const app_ = await insertApp(projectId);
  const environment = await insertEnvironment(projectId, fileType);
  return { projectId, appId: app_.id, environmentId: environment.id };
}

async function insertScope(userId: string, projectId: string, set: TScopeSet): Promise<void> {
  const id = crypto.randomUUID();
  const at = Date.now();
  await db.insert(scopes).values({
    id,
    userId,
    projectId,
    canRead: set.canRead,
    canWrite: set.canWrite,
    createdAt: at,
    updatedAt: at,
  });
  if (set.appIds !== undefined && set.appIds.length > 0) {
    await db.insert(scopeApps).values(set.appIds.map((appId) => ({ scopeId: id, appId })));
  }
}

function envPath(target: TTarget): string {
  return `/api/v1/projects/${target.projectId}/apps/${target.appId}/envs/${target.environmentId}`;
}

function authed(token: string, extra: Record<string, string> = {}): Record<string, string> {
  return { Authorization: `Bearer ${token}`, ...extra };
}

async function request(path: string, init: RequestInit = {}): Promise<Response> {
  return await app.request(`${BASE}${path}`, init, { DB: env.DB });
}

async function requestProjects(token: string): Promise<Response> {
  return await request("/api/v1/projects", { headers: authed(token) });
}

async function getEnv(
  target: TTarget,
  token: string,
  headers: Record<string, string> = {},
): Promise<Response> {
  return await request(envPath(target), { headers: authed(token, headers) });
}

async function putEnv(target: TTarget, token: string, body: unknown): Promise<Response> {
  return await request(envPath(target), {
    method: "PUT",
    headers: authed(token, { "Content-Type": "application/json" }),
    body: JSON.stringify(body),
  });
}

function writeBody(
  expectedRevision: number,
  values: Record<string, string>,
  force = false,
): Record<string, unknown> {
  return { expectedRevision, values, force };
}

async function expectError(response: Response, status: number, code: TErrorCode): Promise<void> {
  expect(response.status).toBe(status);
  expect(ZErrorEnvelope.parse(await response.json()).error.code).toBe(code);
}

async function expectValidation(
  response: Response,
): Promise<readonly z.infer<typeof ZFieldError>[]> {
  expect(response.status).toBe(422);
  const body = ZValidationBody.parse(await response.json());
  return body.error.details;
}

async function readDocBody(response: Response): Promise<z.infer<typeof ZEnvReadResponse>> {
  expect(response.status).toBe(200);
  return ZEnvReadResponse.parse(await response.json());
}

type TAuditRow = {
  readonly action: string;
  readonly project_id: string | null;
  readonly app_id: string | null;
  readonly environment_id: string | null;
  readonly meta: string | null;
  readonly ip: string | null;
};

/** Newest audit row for one action + environment (rowid breaks same-ms ties). */
async function latestAudit(action: string, environmentId: string): Promise<TAuditRow | null> {
  return await env.DB.prepare(
    "SELECT action, project_id, app_id, environment_id, meta, ip FROM audit_log " +
      "WHERE action = ? AND environment_id = ? ORDER BY rowid DESC LIMIT 1",
  )
    .bind(action, environmentId)
    .first<TAuditRow>();
}

type TDocRow = {
  readonly revision: number;
  readonly blob: string | null;
  readonly key_id: string | null;
};

async function docRow(target: TTarget): Promise<TDocRow | null> {
  return await env.DB.prepare(
    "SELECT revision, blob, key_id FROM env_docs WHERE app_id = ? AND environment_id = ?",
  )
    .bind(target.appId, target.environmentId)
    .first<TDocRow>();
}

type TSeed = {
  readonly owner: TTestUser;
  readonly admin: TTestUser;
  readonly listUser: TTestUser;
  readonly reader: TTestUser;
  readonly writer: TTestUser;
  readonly noScope: TTestUser;
  readonly perApp: TTestUser;
  readonly lateApp: TTestUser;
  readonly listProject: TProject;
  readonly listApp: TApp;
  readonly listEnv: TEnvironment;
  readonly readerProject: TProject;
  readonly readerTarget: TTarget;
  readonly writerProject: TProject;
  readonly writerTarget: TTarget;
  readonly perAppTarget: TTarget;
  readonly perAppOtherTarget: TTarget;
  readonly lateAppTarget: TTarget;
  readonly adminTarget: TTarget;
  readonly allProjectIds: readonly string[];
};

let seed: TSeed;

beforeAll(async () => {
  const owner = await insertUser("owner");
  const admin = await insertUser("admin");
  const listUser = await insertUser("user");
  const reader = await insertUser("user");
  const writer = await insertUser("user");
  const noScope = await insertUser("user");
  const perApp = await insertUser("user");
  const lateApp = await insertUser("user");

  // Dedicated project for the list assertions: nothing else writes into it.
  const listProject = await insertProject(owner.user.id);
  const listApp = await insertApp(listProject.id);
  const listEnv = await insertEnvironment(listProject.id, ".env");
  await insertScope(listUser.user.id, listProject.id, { canRead: true, canWrite: false });

  // Read-only scope, whole project.
  const readerProject = await insertProject(owner.user.id);
  const readerApp = await insertApp(readerProject.id);
  const readerEnv = await insertEnvironment(readerProject.id, ".env");
  await insertScope(reader.user.id, readerProject.id, { canRead: true, canWrite: false });
  const readerTarget: TTarget = {
    projectId: readerProject.id,
    appId: readerApp.id,
    environmentId: readerEnv.id,
  };

  // Write-only scope, whole project.
  const writerProject = await insertProject(owner.user.id);
  const writerApp = await insertApp(writerProject.id);
  const writerEnv = await insertEnvironment(writerProject.id, ".env");
  await insertScope(writer.user.id, writerProject.id, { canRead: false, canWrite: true });
  const writerTarget: TTarget = {
    projectId: writerProject.id,
    appId: writerApp.id,
    environmentId: writerEnv.id,
  };

  // Per-app scope: one app allowed, a sibling app in the same project is not.
  const perAppProject = await insertProject(owner.user.id);
  const scopedApp = await insertApp(perAppProject.id);
  const unscopedApp = await insertApp(perAppProject.id);
  const perAppEnv = await insertEnvironment(perAppProject.id, ".env");
  await insertScope(perApp.user.id, perAppProject.id, {
    canRead: true,
    canWrite: true,
    appIds: [scopedApp.id],
  });

  // Whole-project scope granted before the app exists.
  const lateProject = await insertProject(owner.user.id);
  await insertScope(lateApp.user.id, lateProject.id, { canRead: true, canWrite: true });
  const lateTarget = await insertTarget(lateProject.id, ".dev.vars");

  // Admin/owner bypass fixture: no scope rows at all.
  const adminProject = await insertProject(owner.user.id);
  const adminTarget = await insertTarget(adminProject.id);

  seed = {
    owner,
    admin,
    listUser,
    reader,
    writer,
    noScope,
    perApp,
    lateApp,
    listProject,
    listApp,
    listEnv,
    readerProject,
    readerTarget,
    writerProject,
    writerTarget,
    perAppTarget: {
      projectId: perAppProject.id,
      appId: scopedApp.id,
      environmentId: perAppEnv.id,
    },
    perAppOtherTarget: {
      projectId: perAppProject.id,
      appId: unscopedApp.id,
      environmentId: perAppEnv.id,
    },
    lateAppTarget: lateTarget,
    adminTarget,
    allProjectIds: [
      listProject.id,
      readerProject.id,
      writerProject.id,
      perAppProject.id,
      lateProject.id,
      adminProject.id,
    ],
  };
});

describe("GET /api/v1/projects", () => {
  it("lists only the caller's scoped projects, with apps and environments", async () => {
    const response = await requestProjects(seed.listUser.token);
    expect(response.status).toBe(200);

    const body = ZProjectsResponse.parse(await response.json());
    expect(body.projects).toEqual([
      {
        id: seed.listProject.id,
        name: seed.listProject.name,
        apps: [{ id: seed.listApp.id, name: seed.listApp.name }],
        environments: [{ id: seed.listEnv.id, name: seed.listEnv.name, fileType: ".env" }],
      },
    ]);
  });

  it("includes projects where the user only has write scope", async () => {
    const body = ZProjectsResponse.parse(await (await requestProjects(seed.writer.token)).json());
    expect(body.projects.map((project) => project.id)).toEqual([seed.writerProject.id]);
  });

  it("returns an empty list for a user with no scope rows", async () => {
    const body = ZProjectsResponse.parse(await (await requestProjects(seed.noScope.token)).json());
    expect(body).toEqual({ projects: [] });
  });

  it("ignores a scope row pointing at a project that no longer exists", async () => {
    const ghost = await insertUser("user");
    await insertScope(ghost.user.id, crypto.randomUUID(), { canRead: true, canWrite: false });

    const body = ZProjectsResponse.parse(await (await requestProjects(ghost.token)).json());
    expect(body).toEqual({ projects: [] });
  });

  it("returns every project for an admin with zero scope rows", async () => {
    const body = ZProjectsResponse.parse(await (await requestProjects(seed.admin.token)).json());
    expect(body.projects.map((project) => project.id).sort()).toEqual(
      [...seed.allProjectIds].sort(),
    );
    // Stable, name-ordered output.
    expect(body.projects.map((project) => project.name)).toEqual(
      [...body.projects.map((project) => project.name)].sort(),
    );
    const late = body.projects.filter((project) => project.id === seed.lateAppTarget.projectId);
    expect(late[0]?.environments.map((environment) => environment.fileType)).toContain(".dev.vars");
  });

  it("returns every project for the owner", async () => {
    const body = ZProjectsResponse.parse(await (await requestProjects(seed.owner.token)).json());
    expect(body.projects.map((project) => project.id).sort()).toEqual(
      [...seed.allProjectIds].sort(),
    );
  });
});

describe("GET env document", () => {
  it("returns the decrypted values and revision to a reader", async () => {
    const target = await insertTarget(seed.readerProject.id);
    const values = { API_KEY: "reader-secret-value", DATABASE_URL: "postgres://reader" };
    expect((await putEnv(target, seed.owner.token, writeBody(0, values))).status).toBe(200);

    const doc = await readDocBody(await getEnv(target, seed.reader.token));
    expect(doc.revision).toBe(1);
    expect(doc.values).toEqual(values);
    expect(typeof doc.updatedAt).toBe("number");
  });

  it("returns revision 0 and no values for a never-written document", async () => {
    const target = await insertTarget(seed.readerProject.id);

    const doc = await readDocBody(await getEnv(target, seed.reader.token));
    expect(doc).toEqual({ revision: 0, values: {}, updatedAt: null });
  });

  it("treats a row with a null blob as never written", async () => {
    const target = await insertTarget(seed.readerProject.id);
    await db.insert(envDocs).values({
      id: crypto.randomUUID(),
      appId: target.appId,
      environmentId: target.environmentId,
      revision: 0,
      blob: null,
      keyId: null,
      updatedAt: Date.now(),
      updatedBy: null,
    });

    const doc = await readDocBody(await getEnv(target, seed.owner.token));
    expect(doc).toEqual({ revision: 0, values: {}, updatedAt: null });
  });

  it("returns 404 for unknown or mismatched ids", async () => {
    const unknownProject: TTarget = {
      projectId: crypto.randomUUID(),
      appId: seed.readerTarget.appId,
      environmentId: seed.readerTarget.environmentId,
    };
    const unknownApp: TTarget = { ...seed.readerTarget, appId: crypto.randomUUID() };
    const foreignApp: TTarget = { ...seed.readerTarget, appId: seed.adminTarget.appId };
    const unknownEnv: TTarget = { ...seed.readerTarget, environmentId: crypto.randomUUID() };
    const foreignEnv: TTarget = {
      ...seed.readerTarget,
      environmentId: seed.adminTarget.environmentId,
    };

    for (const target of [unknownProject, unknownApp, foreignApp, unknownEnv, foreignEnv]) {
      await expectError(await getEnv(target, seed.owner.token), 404, "NOT_FOUND");
    }
    await expectError(
      await putEnv(unknownEnv, seed.owner.token, writeBody(0, { A: "1" })),
      404,
      "NOT_FOUND",
    );
  });

  it("denies a user without any scope", async () => {
    await expectError(await getEnv(seed.readerTarget, seed.noScope.token), 403, "FORBIDDEN");
  });

  it("denies an app outside a per-app scope", async () => {
    expect(
      (await putEnv(seed.perAppTarget, seed.perApp.token, writeBody(0, { A: "1" }))).status,
    ).toBe(200);
    expect((await getEnv(seed.perAppTarget, seed.perApp.token)).status).toBe(200);

    await expectError(await getEnv(seed.perAppOtherTarget, seed.perApp.token), 403, "FORBIDDEN");
    await expectError(
      await putEnv(seed.perAppOtherTarget, seed.perApp.token, writeBody(0, { A: "1" })),
      403,
      "FORBIDDEN",
    );
  });

  it("covers apps created after a whole-project scope was set", async () => {
    const doc = await readDocBody(await getEnv(seed.lateAppTarget, seed.lateApp.token));
    expect(doc.revision).toBe(0);
    expect(
      (await putEnv(seed.lateAppTarget, seed.lateApp.token, writeBody(0, { LATE: "1" }))).status,
    ).toBe(200);
  });

  it("lets admins and the owner read and write without scope rows", async () => {
    const target = seed.adminTarget;
    expect((await getEnv(target, seed.admin.token)).status).toBe(200);
    expect((await putEnv(target, seed.admin.token, writeBody(0, { ADMIN: "1" }))).status).toBe(200);
    expect((await getEnv(target, seed.owner.token)).status).toBe(200);
    expect((await putEnv(target, seed.owner.token, writeBody(1, { OWNER: "2" }))).status).toBe(200);
  });
});

describe("scope separation", () => {
  it("lets a read-only user read but not write", async () => {
    const target = await insertTarget(seed.readerProject.id);
    expect((await putEnv(target, seed.owner.token, writeBody(0, { R: "1" }))).status).toBe(200);

    expect((await getEnv(target, seed.reader.token)).status).toBe(200);
    await expectError(
      await putEnv(target, seed.reader.token, writeBody(1, { R: "2" })),
      403,
      "FORBIDDEN",
    );
  });

  it("lets a write-only user write but not read", async () => {
    expect(
      (await putEnv(seed.writerTarget, seed.writer.token, writeBody(0, { W: "1" }))).status,
    ).toBe(200);
    await expectError(await getEnv(seed.writerTarget, seed.writer.token), 403, "FORBIDDEN");
  });
});

describe("authentication", () => {
  it("rejects requests without a session on every route", async () => {
    await expectError(await request("/api/v1/projects"), 401, "UNAUTHORIZED");
    await expectError(await request(envPath(seed.readerTarget)), 401, "UNAUTHORIZED");
    await expectError(
      await request(envPath(seed.readerTarget), {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(writeBody(0, { A: "1" })),
      }),
      401,
      "UNAUTHORIZED",
    );
  });
});

describe("validation", () => {
  it("rejects malformed ids with field errors", async () => {
    const getFields = await expectValidation(
      await request("/api/v1/projects/not-a-uuid/apps/x/envs/y", {
        headers: authed(seed.owner.token),
      }),
    );
    expect(getFields.map((field) => field.path).sort()).toEqual([
      "appId",
      "environmentId",
      "projectId",
    ]);

    const putFields = await expectValidation(
      await request("/api/v1/projects/not-a-uuid/apps/x/envs/y", {
        method: "PUT",
        headers: authed(seed.owner.token, { "Content-Type": "application/json" }),
        body: JSON.stringify(writeBody(0, { A: "1" })),
      }),
    );
    expect(putFields.length).toBeGreaterThan(0);
  });

  it("rejects a bad env key, too many keys and an oversized value", async () => {
    const target = await insertTarget(seed.readerProject.id);
    const token = seed.owner.token;

    const badKey = await expectValidation(
      await putEnv(target, token, writeBody(0, { "1BAD": "v" })),
    );
    expect(badKey.length).toBeGreaterThan(0);

    const tooManyKeys: Record<string, string> = {};
    for (let index = 0; index < 501; index += 1) {
      tooManyKeys[`KEY_${index}`] = "value";
    }
    const keyCap = await expectValidation(await putEnv(target, token, writeBody(0, tooManyKeys)));
    expect(keyCap.some((field) => field.message.includes("500"))).toBe(true);

    const oversized = await expectValidation(
      await putEnv(target, token, writeBody(0, { BIG: "x".repeat(64_001) })),
    );
    expect(oversized.some((field) => field.path.includes("BIG"))).toBe(true);

    // Nothing above created a document.
    expect(await docRow(target)).toBeNull();
  });

  it("rejects a malformed body and a missing force flag", async () => {
    const target = await insertTarget(seed.readerProject.id);

    const invalidJson = await request(envPath(target), {
      method: "PUT",
      headers: authed(seed.owner.token, { "Content-Type": "application/json" }),
      body: "{not json",
    });
    await expectValidation(invalidJson);

    const missingForce = await putEnv(target, seed.owner.token, {
      expectedRevision: 0,
      values: {},
    });
    await expectValidation(missingForce);
  });

  it("accepts an empty document and re-encrypts it as an empty map", async () => {
    const target = await insertTarget(seed.readerProject.id);
    expect((await putEnv(target, seed.owner.token, writeBody(0, { A: "1", B: "2" }))).status).toBe(
      200,
    );

    const cleared = await putEnv(target, seed.owner.token, writeBody(1, {}));
    expect(cleared.status).toBe(200);
    expect(ZEnvWriteResponse.parse(await cleared.json())).toEqual({ revision: 2 });

    const doc = await readDocBody(await getEnv(target, seed.owner.token));
    expect(doc.revision).toBe(2);
    expect(doc.values).toEqual({});
    expect((await docRow(target))?.blob).toMatch(/^c1\./);
  });
});

describe("CAS writes", () => {
  it("creates a document on expectedRevision 0", async () => {
    const target = await insertTarget(seed.readerProject.id);
    const response = await putEnv(target, seed.owner.token, writeBody(0, { FIRST: "1" }));

    expect(response.status).toBe(200);
    expect(ZEnvWriteResponse.parse(await response.json())).toEqual({ revision: 1 });
    expect((await docRow(target))?.revision).toBe(1);
  });

  it("rejects a stale revision with the current revision and no values", async () => {
    const target = await insertTarget(seed.readerProject.id);
    const values = { TOKEN_ONE: "value-one-plaintext", TOKEN_TWO: "value-two-plaintext" };
    expect((await putEnv(target, seed.owner.token, writeBody(0, values))).status).toBe(200);

    const response = await putEnv(
      target,
      seed.owner.token,
      writeBody(0, { ATTEMPT: "attempt-plaintext" }),
    );
    expect(response.status).toBe(409);
    const body = ZConflictBody.parse(await response.json());
    expect(body.error.details).toEqual({ currentRevision: 1 });

    const raw = JSON.stringify(body);
    for (const text of [
      ...Object.keys(values),
      ...Object.values(values),
      "ATTEMPT",
      "attempt-plaintext",
    ]) {
      expect(raw).not.toContain(text);
    }
  });

  it("lets exactly one of two writes at the same revision win", async () => {
    const target = await insertTarget(seed.readerProject.id);
    const token = seed.owner.token;

    const first = await putEnv(target, token, writeBody(0, { WINNER: "first" }));
    const second = await putEnv(target, token, writeBody(0, { WINNER: "second" }));

    expect([first.status, second.status].sort()).toEqual([200, 409]);
    expect((await docRow(target))?.revision).toBe(1);
    const doc = await readDocBody(await getEnv(target, token));
    expect(doc.values).toEqual({ WINNER: "first" });
  });

  it("bumps the revision when force skips the check", async () => {
    const target = await insertTarget(seed.readerProject.id);
    expect((await putEnv(target, seed.owner.token, writeBody(0, { A: "1" }))).status).toBe(200);

    const forced = await putEnv(target, seed.owner.token, writeBody(42, { A: "2" }, true));
    expect(forced.status).toBe(200);
    expect(ZEnvWriteResponse.parse(await forced.json())).toEqual({ revision: 2 });
    expect((await readDocBody(await getEnv(target, seed.owner.token))).values).toEqual({ A: "2" });
  });

  it("creates a document with force when none exists", async () => {
    const target = await insertTarget(seed.readerProject.id);
    const forced = await putEnv(target, seed.owner.token, writeBody(7, { A: "1" }, true));

    expect(forced.status).toBe(200);
    expect(ZEnvWriteResponse.parse(await forced.json())).toEqual({ revision: 1 });
  });

  it("rejects expectedRevision 0 once the document exists", async () => {
    const target = await insertTarget(seed.readerProject.id);
    expect((await putEnv(target, seed.owner.token, writeBody(0, { A: "1" }))).status).toBe(200);

    const response = await putEnv(target, seed.owner.token, writeBody(0, { A: "2" }));
    expect(response.status).toBe(409);
    const body = ZConflictBody.parse(await response.json());
    expect(body.error.details.currentRevision).toBe(1);
  });

  it("rejects an expectedRevision above the stored one", async () => {
    const target = await insertTarget(seed.readerProject.id);
    expect((await putEnv(target, seed.owner.token, writeBody(0, { A: "1" }))).status).toBe(200);

    const response = await putEnv(target, seed.owner.token, writeBody(9, { A: "2" }));
    expect(response.status).toBe(409);
    const body = ZConflictBody.parse(await response.json());
    expect(body.error.details.currentRevision).toBe(1);
  });

  it("rejects a non-zero expectedRevision for a document that does not exist", async () => {
    const target = await insertTarget(seed.readerProject.id);

    const response = await putEnv(target, seed.owner.token, writeBody(5, { A: "1" }));
    expect(response.status).toBe(409);
    const body = ZConflictBody.parse(await response.json());
    expect(body.error.details.currentRevision).toBe(0);
  });
});

describe("crypto at rest", () => {
  it("stores only the encrypted blob and never reuses an IV", async () => {
    const target = await insertTarget(seed.readerProject.id);
    const values = {
      API_KEY: "at-rest-secret-plaintext",
      DATABASE_URL: "postgres://at-rest-plaintext",
    };
    const token = seed.owner.token;

    expect((await putEnv(target, token, writeBody(0, values))).status).toBe(200);
    const first = await docRow(target);
    expect(first?.blob).toMatch(/^c1\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+$/);
    expect(first?.key_id).toBe("k1");

    const row = await env.DB.prepare(
      "SELECT * FROM env_docs WHERE app_id = ? AND environment_id = ?",
    )
      .bind(target.appId, target.environmentId)
      .first<Record<string, unknown>>();
    const dump = JSON.stringify(row);
    for (const secret of [...Object.keys(values), ...Object.values(values)]) {
      expect(dump).not.toContain(secret);
    }

    expect((await putEnv(target, token, writeBody(1, values))).status).toBe(200);
    const second = await docRow(target);
    expect(second?.revision).toBe(2);
    expect(second?.blob).not.toBe(first?.blob);
  });
});

describe("audit", () => {
  it("records env.read with the revision and every id column", async () => {
    const target = await insertTarget(seed.readerProject.id);
    expect((await putEnv(target, seed.owner.token, writeBody(0, { A: "1" }))).status).toBe(200);

    const response = await getEnv(target, seed.owner.token, { "CF-Connecting-IP": "203.0.113.9" });
    expect(response.status).toBe(200);

    const row = await latestAudit("env.read", target.environmentId);
    expect(row).not.toBeNull();
    expect(row).toMatchObject({
      action: "env.read",
      project_id: target.projectId,
      app_id: target.appId,
      environment_id: target.environmentId,
      ip: "203.0.113.9",
    });
    expect(JSON.parse(row?.meta ?? "null")).toEqual({ revision: 1 });
  });

  it("records env.read for a never-written document with revision 0", async () => {
    const target = await insertTarget(seed.readerProject.id);
    expect((await getEnv(target, seed.owner.token)).status).toBe(200);

    const row = await latestAudit("env.read", target.environmentId);
    expect(JSON.parse(row?.meta ?? "null")).toEqual({ revision: 0 });
    expect(row?.ip).toBeNull();
  });

  it("records env.write with forced false", async () => {
    const target = await insertTarget(seed.readerProject.id);
    expect((await putEnv(target, seed.owner.token, writeBody(0, { A: "1" }))).status).toBe(200);

    const row = await latestAudit("env.write", target.environmentId);
    expect(row).toMatchObject({
      action: "env.write",
      project_id: target.projectId,
      app_id: target.appId,
      environment_id: target.environmentId,
    });
    expect(JSON.parse(row?.meta ?? "null")).toEqual({ revision: 1, forced: false });
  });

  it("records env.force_write with forced true", async () => {
    const target = await insertTarget(seed.readerProject.id);
    expect((await putEnv(target, seed.owner.token, writeBody(0, { A: "1" }))).status).toBe(200);
    expect((await putEnv(target, seed.owner.token, writeBody(99, { A: "2" }, true))).status).toBe(
      200,
    );

    const row = await latestAudit("env.force_write", target.environmentId);
    expect(row).toMatchObject({
      action: "env.force_write",
      project_id: target.projectId,
      app_id: target.appId,
      environment_id: target.environmentId,
    });
    expect(JSON.parse(row?.meta ?? "null")).toEqual({ revision: 2, forced: true });
  });

  it("never writes env keys or values into the audit table", async () => {
    const target = await insertTarget(seed.readerProject.id);
    const values = { AUDIT_PROBE_KEY: "audit-probe-value-xyz" };
    expect((await putEnv(target, seed.owner.token, writeBody(0, values))).status).toBe(200);
    expect((await getEnv(target, seed.owner.token)).status).toBe(200);

    const rows = await env.DB.prepare("SELECT * FROM audit_log").all<Record<string, unknown>>();
    const dump = JSON.stringify(rows.results);
    expect(dump).not.toContain("AUDIT_PROBE_KEY");
    expect(dump).not.toContain("audit-probe-value-xyz");
  });
});
