import { applyD1Migrations, env } from "cloudflare:test";
import { eq } from "drizzle-orm";
import { Hono } from "hono";
import { beforeAll, describe, expect, it } from "vitest";
import { getClient } from "../src/db/client";
import { apps, projects, scopeApps, scopes, sessions, users } from "../src/db/schema";
import type { TWorkerEnv } from "../src/env";
import { genToken, hashToken } from "../src/lib/crypto";
import { ZErrorEnvelope } from "../src/lib/errors";
import { create } from "../src/lib/sessions";
import type { HonoAppEnv } from "../src/middleware/auth";
import { meRouter, ZMeResponse } from "../src/routes/me";
import type { TRole, TUser } from "../src/types";

/**
 * `GET /api/v1/me` + logout over the real D1 schema and real sessions
 * (plans/12-server-testing.md). The router is mounted here the same way the
 * later wiring wave mounts it, keeping `src/index.ts` untouched.
 */

const BASE = "https://coon.test";

const ENV: TWorkerEnv = {
  COON_SERVER_NAME: "coon",
  COON_OWNER_EMAIL: "owner@test.dev",
  COON_MASTER_KEY: "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=",
  COON_GITHUB_CLIENT_ID: "test-client-id",
  COON_GITHUB_CLIENT_SECRET: "test-secret",
  DB: env.DB,
  CHAT_ROOM: env.CHAT_ROOM,
};

const app = new Hono<HonoAppEnv>();
app.route("/", meRouter);

const db = getClient(env.DB);

beforeAll(async () => {
  await applyD1Migrations(env.DB, env.TEST_MIGRATIONS);
});

async function request(path: string, init: RequestInit = {}): Promise<Response> {
  return await app.request(`${BASE}${path}`, init, ENV);
}

function bearer(token: string): RequestInit {
  return { headers: { Authorization: `Bearer ${token}`, "cf-connecting-ip": "10.0.0.1" } };
}

async function seedUser(role: TRole = "user"): Promise<TUser> {
  const id = crypto.randomUUID();
  const now = Date.now();
  const user: TUser = {
    id,
    email: `me-${id}@test.dev`,
    githubLogin: null,
    name: "Me Tester",
    role,
    createdAt: now,
    updatedAt: now,
  };
  await db.insert(users).values({ ...user, githubId: null });
  return user;
}

async function seedProject(name: string, createdBy: string): Promise<string> {
  const id = crypto.randomUUID();
  const now = Date.now();
  await db.insert(projects).values({ id, name, createdBy, createdAt: now, updatedAt: now });
  return id;
}

async function seedApp(projectId: string, name: string): Promise<string> {
  const id = crypto.randomUUID();
  const now = Date.now();
  await db.insert(apps).values({ id, projectId, name, createdAt: now, updatedAt: now });
  return id;
}

async function seedScope(input: {
  readonly userId: string;
  readonly projectId: string;
  readonly canRead: boolean;
  readonly canWrite: boolean;
  readonly appIds: readonly string[];
}): Promise<string> {
  const id = crypto.randomUUID();
  const now = Date.now();
  await db.insert(scopes).values({
    id,
    userId: input.userId,
    projectId: input.projectId,
    canRead: input.canRead,
    canWrite: input.canWrite,
    createdAt: now,
    updatedAt: now,
  });
  for (const appId of input.appIds) {
    await db.insert(scopeApps).values({ scopeId: id, appId });
  }
  return id;
}

async function countSessions(userId: string): Promise<number> {
  const rows = await db
    .select({ tokenHash: sessions.tokenHash })
    .from(sessions)
    .where(eq(sessions.userId, userId));
  return rows.length;
}

async function expectError(response: Response, status: number, code: string): Promise<void> {
  expect(response.status).toBe(status);
  const body = ZErrorEnvelope.parse(await response.json());
  expect(body.error.code).toBe(code);
}

describe("GET /api/v1/me", () => {
  it("returns the user plus whole-project and per-app scope summaries", async () => {
    const user = await seedUser();
    const admin = await seedUser("admin");
    const alpha = await seedProject("alpha", admin.id);
    const beta = await seedProject("beta", admin.id);
    const betaApp = await seedApp(beta, "api");
    await seedApp(alpha, "web");

    await seedScope({
      userId: user.id,
      projectId: alpha,
      canRead: true,
      canWrite: false,
      appIds: [],
    });
    await seedScope({
      userId: user.id,
      projectId: beta,
      canRead: false,
      canWrite: true,
      appIds: [betaApp],
    });

    const { token } = await create(db, user.id);
    const response = await request("/api/v1/me", bearer(token));

    expect(response.status).toBe(200);
    const body = ZMeResponse.parse(await response.json());
    expect(body.user).toEqual(user);
    expect(body.scopes).toEqual([
      {
        projectId: alpha,
        projectName: "alpha",
        canRead: true,
        canWrite: false,
        appIds: [],
      },
      {
        projectId: beta,
        projectName: "beta",
        canRead: false,
        canWrite: true,
        appIds: [betaApp],
      },
    ]);
  });

  it("returns an empty scope list for a user with no scope rows", async () => {
    const user = await seedUser();
    const { token } = await create(db, user.id);

    const response = await request("/api/v1/me", bearer(token));
    expect(response.status).toBe(200);
    expect(ZMeResponse.parse(await response.json())).toEqual({ user, scopes: [] });
  });

  it("returns an empty scope list for the owner and for admins (scope bypass)", async () => {
    const owner = await seedUser("owner");
    const admin = await seedUser("admin");
    const ownerToken = (await create(db, owner.id)).token;
    const adminToken = (await create(db, admin.id)).token;

    for (const token of [ownerToken, adminToken]) {
      const response = await request("/api/v1/me", bearer(token));
      expect(response.status).toBe(200);
      expect(ZMeResponse.parse(await response.json())).toMatchObject({ scopes: [] });
    }
  });

  it("accepts the session cookie", async () => {
    const user = await seedUser();
    const { token } = await create(db, user.id);

    const response = await request("/api/v1/me", {
      headers: { Cookie: `coon_session=${token}` },
    });
    expect(response.status).toBe(200);
    expect(ZMeResponse.parse(await response.json())).toEqual({ user, scopes: [] });
  });

  it("rejects a request without a token with 401 UNAUTHORIZED", async () => {
    await expectError(await request("/api/v1/me"), 401, "UNAUTHORIZED");
  });

  it("rejects a garbage token with 401 UNAUTHORIZED", async () => {
    await expectError(
      await request("/api/v1/me", bearer("definitely-not-a-session-token")),
      401,
      "UNAUTHORIZED",
    );
  });

  it("rejects an expired session with 401 and deletes the stale row", async () => {
    const user = await seedUser();
    const token = genToken();
    await db.insert(sessions).values({
      tokenHash: await hashToken(token),
      userId: user.id,
      createdAt: Date.now() - 2 * 86_400_000,
      expiresAt: Date.now() - 1,
    });
    expect(await countSessions(user.id)).toBe(1);

    await expectError(await request("/api/v1/me", bearer(token)), 401, "UNAUTHORIZED");
    expect(await countSessions(user.id)).toBe(0);
  });
});

describe("POST /api/v1/auth/logout", () => {
  it("deletes the cookie session it was presented with", async () => {
    const user = await seedUser();
    const first = await create(db, user.id);
    const second = await create(db, user.id);

    const response = await request("/api/v1/auth/logout", {
      method: "POST",
      headers: {
        Cookie: `coon_session=${first.token}`,
        "cf-connecting-ip": "10.0.0.2",
        "user-agent": "coon-test",
      },
    });
    expect(response.status).toBe(200);
    expect(await response.json()).toEqual({ ok: true });

    expect(await countSessions(user.id)).toBe(1);
    expect((await request("/api/v1/me", bearer(first.token))).status).toBe(401);
    expect((await request("/api/v1/me", bearer(second.token))).status).toBe(200);
  });

  it("rejects an unauthenticated logout with 401", async () => {
    await expectError(
      await request("/api/v1/auth/logout", { method: "POST" }),
      401,
      "UNAUTHORIZED",
    );
  });
});
