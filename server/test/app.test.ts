import { applyD1Migrations, env, SELF } from "cloudflare:test";
import { beforeAll, describe, expect, it } from "vitest";
import { z } from "zod";
import { getClient } from "../src/db/client";
import { auditLog, oauthChallenges, rateLimits, sessions, users } from "../src/db/schema";
import type { TWorkerEnv } from "../src/env";
import { scheduled } from "../src/index";
import { genToken, hashToken } from "../src/lib/crypto";
import { ZErrorEnvelope, ZFieldError } from "../src/lib/errors";
import { create } from "../src/lib/sessions";
import type { TRole, TUser } from "../src/types";

/**
 * Full-assembly smoke tests: the real `src/index.ts` (boot guard, every mounted
 * router, catch-all 404, cron handler) over the real D1 schema, via `SELF` from
 * the workers pool. Router behaviour is covered in its own files; this file only
 * proves the wiring (plans/12-server-testing.md).
 */

const BASE = "https://coon.test";

const CLIENT_SECRET = "test-secret";

const HOUR_MS = 3_600_000;

const DAY_MS = 24 * HOUR_MS;

/** Retention window under test; matches plans/06-audit.md. */
const RETENTION_MS = 90 * DAY_MS;

/** Same fixed test key as `vitest.config.ts` (base64 of 32 ASCII bytes). */
const ENV: TWorkerEnv = {
  COON_SERVER_NAME: "coon",
  COON_OWNER_EMAIL: "owner@test.dev",
  COON_MASTER_KEY: "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=",
  COON_GITHUB_CLIENT_ID: "test-client-id",
  COON_GITHUB_CLIENT_SECRET: CLIENT_SECRET,
  DB: env.DB,
  CHAT_ROOM: env.CHAT_ROOM,
};

const db = getClient(env.DB);

// The boot guard on the first request writes `server_meta` + the owner row, so
// the schema has to exist before any `SELF.fetch` (plans/12-server-testing.md).
beforeAll(async () => {
  await applyD1Migrations(env.DB, env.TEST_MIGRATIONS);
});

/** Working 422 shape on the wire (plans/01-standards.md). */
const ZValidationBody = z.object({
  error: z.object({
    code: z.literal("VALIDATION"),
    message: z.literal("validation failed"),
    details: z.array(ZFieldError),
  }),
});

async function expectError(response: Response, status: number, code: string): Promise<void> {
  expect(response.status).toBe(status);
  const body = ZErrorEnvelope.parse(await response.json());
  expect(body.error.code).toBe(code);
}

async function countRows(query: string, ...params: unknown[]): Promise<number> {
  const row = await env.DB.prepare(query)
    .bind(...params)
    .first<{ n: number }>();
  return row?.n ?? 0;
}

async function insertUser(role: TRole = "user"): Promise<TUser> {
  const at = Date.now();
  const user: TUser = {
    id: crypto.randomUUID(),
    email: `app-${crypto.randomUUID()}@test.dev`,
    githubLogin: null,
    name: null,
    role,
    createdAt: at,
    updatedAt: at,
  };
  await db.insert(users).values({ ...user, githubId: null });
  return user;
}

async function seedSession(userId: string, expiresAt: number): Promise<string> {
  const token = genToken();
  await db.insert(sessions).values({
    tokenHash: await hashToken(token),
    userId,
    createdAt: expiresAt - DAY_MS,
    expiresAt,
  });
  return token;
}

/** `audit_log` has 10 columns, so at most 10 rows fit D1's 100-parameter insert limit. */
const AUDIT_INSERT_CHUNK = 10;

async function insertAuditRows(count: number, at: number, actorId: string): Promise<void> {
  type TAuditInsert = typeof auditLog.$inferInsert;

  for (let start = 0; start < count; start += AUDIT_INSERT_CHUNK) {
    const size = Math.min(AUDIT_INSERT_CHUNK, count - start);
    const rows: TAuditInsert[] = Array.from({ length: size }, () => ({
      id: crypto.randomUUID(),
      at,
      actorId,
      action: "logout",
    }));
    await db.insert(auditLog).values(rows);
  }
}

/** The cron handler ignores the controller and ctx; these stubs stand in for them. */
function runScheduled(): Promise<void> {
  return scheduled({ cron: "0 3 * * *", scheduledTime: Date.now() }, ENV, {
    waitUntil: () => undefined,
  });
}

describe("app assembly", () => {
  it("serves GET /health", async () => {
    const response = await SELF.fetch(`${BASE}/health`);
    expect(response.status).toBe(200);
    expect(await response.json()).toEqual({ ok: true });
  });

  it("serves GET /api/v1/config without the client secret", async () => {
    const response = await SELF.fetch(`${BASE}/api/v1/config`);
    expect(response.status).toBe(200);

    const raw = await response.text();
    expect(raw).not.toContain(CLIENT_SECRET);
    expect(JSON.parse(raw)).toEqual({
      serverName: "coon",
      apiVersion: "v1",
      githubClientId: "test-client-id",
    });
  });

  it("emits 422 details as the spec field-error array from a mounted router", async () => {
    const response = await SELF.fetch(`${BASE}/api/v1/oauth/start`, {
      method: "POST",
      headers: { "Content-Type": "application/json", "CF-Connecting-IP": "10.9.9.9" },
      body: JSON.stringify({ state: "short" }),
    });
    expect(response.status).toBe(422);

    const body = ZValidationBody.parse(await response.json());
    expect(body.error.details.map((issue) => issue.path)).toEqual([
      "state",
      "codeChallenge",
      "redirectUri",
    ]);
  });

  it("answers unknown paths with the JSON 404 envelope", async () => {
    await expectError(await SELF.fetch(`${BASE}/api/v1/nope`), 404, "NOT_FOUND");
    await expectError(await SELF.fetch(`${BASE}/nope`), 404, "NOT_FOUND");
  });

  it("keeps the catch-all last: a trailing slash on a real route is a 404, not a 401", async () => {
    await expectError(await SELF.fetch(`${BASE}/api/v1/me/`), 404, "NOT_FOUND");
    await expectError(await SELF.fetch(`${BASE}/health/`), 404, "NOT_FOUND");
  });

  it("rejects GET /api/v1/me without a token with 401 UNAUTHORIZED", async () => {
    await expectError(await SELF.fetch(`${BASE}/api/v1/me`), 401, "UNAUTHORIZED");
  });

  it("rejects GET /api/v1/admin/slots without a token with 401 UNAUTHORIZED", async () => {
    await expectError(await SELF.fetch(`${BASE}/api/v1/admin/slots`), 401, "UNAUTHORIZED");
  });

  it("rejects POST /api/v1/admin/slots from a user session with 403 FORBIDDEN", async () => {
    const user = await insertUser("user");
    const { token } = await create(db, user.id);
    const email = `refused-${crypto.randomUUID()}@test.dev`;

    const response = await SELF.fetch(`${BASE}/api/v1/admin/slots`, {
      method: "POST",
      headers: {
        Authorization: `Bearer ${token}`,
        "Content-Type": "application/json",
      },
      body: JSON.stringify({ email }),
    });
    await expectError(response, 403, "FORBIDDEN");
    expect(await countRows("SELECT COUNT(*) AS n FROM users WHERE email = ?", email)).toBe(0);
  });
});

describe("scheduled cron handler", () => {
  it("cleans expired sessions/challenges, stale rate buckets and old audit rows only", async () => {
    const now = Date.now();
    const user = await insertUser();

    // Expired and live session.
    await seedSession(user.id, now - 1);
    await seedSession(user.id, now + DAY_MS);

    // Expired and live OAuth challenge.
    await db.insert(oauthChallenges).values({
      state: genToken(),
      codeChallenge: genToken(),
      codeVerifier: null,
      redirectUri: "http://127.0.0.1:51789/callback",
      createdAt: now - HOUR_MS,
      expiresAt: now - 1,
    });
    const liveState = genToken();
    await db.insert(oauthChallenges).values({
      state: liveState,
      codeChallenge: genToken(),
      codeVerifier: null,
      redirectUri: "http://127.0.0.1:51789/callback",
      createdAt: now,
      expiresAt: now + HOUR_MS,
    });

    // Stale (older than the 90-day retention) and active rate buckets.
    await db
      .insert(rateLimits)
      .values({ bucket: "oauth:stale", count: 3, windowStart: now - RETENTION_MS - 1 });
    await db
      .insert(rateLimits)
      .values({ bucket: "oauth:active", count: 1, windowStart: now - HOUR_MS });

    // Old audit rows (past retention) and recent ones.
    const actorId = crypto.randomUUID();
    await insertAuditRows(3, now - RETENTION_MS - 1, actorId);
    await insertAuditRows(2, now - HOUR_MS, actorId);

    await runScheduled();

    expect(await countRows("SELECT COUNT(*) AS n FROM sessions WHERE user_id = ?", user.id)).toBe(
      1,
    );
    expect(
      await countRows(
        "SELECT COUNT(*) AS n FROM sessions WHERE user_id = ? AND expires_at < ?",
        user.id,
        now,
      ),
    ).toBe(0);
    expect(
      await countRows("SELECT COUNT(*) AS n FROM oauth_challenges WHERE expires_at < ?", now),
    ).toBe(0);
    expect(
      await countRows("SELECT COUNT(*) AS n FROM oauth_challenges WHERE state = ?", liveState),
    ).toBe(1);
    expect(
      await countRows(
        "SELECT COUNT(*) AS n FROM rate_limits WHERE bucket IN ('oauth:stale', 'oauth:active')",
      ),
    ).toBe(1);
    expect(
      await countRows("SELECT COUNT(*) AS n FROM rate_limits WHERE bucket = 'oauth:active'"),
    ).toBe(1);

    // Audit retention: only the rows older than 90 days are gone.
    expect(await countRows("SELECT COUNT(*) AS n FROM audit_log WHERE actor_id = ?", actorId)).toBe(
      2,
    );
    expect(
      await countRows(
        "SELECT COUNT(*) AS n FROM audit_log WHERE actor_id = ? AND at < ?",
        actorId,
        now - RETENTION_MS,
      ),
    ).toBe(0);
  });

  it("drains an audit backlog across 500-row batches inside one run", async () => {
    const now = Date.now();
    const actorId = crypto.randomUUID();
    const total = 1200;
    await insertAuditRows(total, now - RETENTION_MS - 1, actorId);
    expect(await countRows("SELECT COUNT(*) AS n FROM audit_log WHERE actor_id = ?", actorId)).toBe(
      total,
    );

    await runScheduled();

    expect(await countRows("SELECT COUNT(*) AS n FROM audit_log WHERE actor_id = ?", actorId)).toBe(
      0,
    );
  });
});
