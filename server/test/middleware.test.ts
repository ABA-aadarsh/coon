import { applyD1Migrations, env } from "cloudflare:test";
import { Hono } from "hono";
import { beforeAll, describe, expect, it } from "vitest";
import { getClient } from "../src/db/client";
import { sessions, users } from "../src/db/schema";
import { genToken, hashToken } from "../src/lib/crypto";
import { type TErrorCode, ZErrorEnvelope } from "../src/lib/errors";
import { create } from "../src/lib/sessions";
import { authMiddleware, type HonoAppEnv } from "../src/middleware/auth";
import { requireAdmin, requireOwner } from "../src/middleware/require-role";
import type { TRole, TUser } from "../src/types";

/**
 * Middleware integration over the real D1 schema and the real token hashing —
 * sessions never touch the master key, so this file does not call `initCrypto`
 * (plans/12-server-testing.md). `Cloudflare.Env` with `DB`/`TEST_MIGRATIONS` is
 * declared in `test/bootstrap.test.ts` for the whole test program.
 */
beforeAll(async () => {
  await applyD1Migrations(env.DB, env.TEST_MIGRATIONS);
});

const db = getClient(env.DB);

const BASE = "https://coon.test";

/** A minimal app exactly as phase 3 mounts the middleware: auth, then a role gate. */
const app = new Hono<HonoAppEnv>();

app.get("/me", authMiddleware(), (c) => c.json({ user: c.get("user") }));
app.get("/owner", authMiddleware(), requireOwner(), (c) => c.json({ ok: true }));
app.get("/admin", authMiddleware(), requireAdmin(), (c) => c.json({ ok: true }));
// Deliberately missing `authMiddleware` — exercises the safe 401 default.
app.get("/owner-no-auth", requireOwner(), (c) => c.json({ ok: true }));

async function request(path: string, headers: Record<string, string> = {}): Promise<Response> {
  return await app.request(`${BASE}${path}`, { headers }, { DB: env.DB });
}

function bearer(token: string): Record<string, string> {
  return { Authorization: `Bearer ${token}` };
}

async function insertUser(role: TRole, name: string): Promise<TUser> {
  const id = crypto.randomUUID();
  const now = Date.now();
  const user: TUser = {
    id,
    email: `${id}@middleware.test`,
    githubLogin: null,
    name,
    role,
    createdAt: now,
    updatedAt: now,
  };
  await db.insert(users).values({ ...user, githubId: null });
  return user;
}

async function countSessions(userId: string): Promise<number> {
  const row = await env.DB.prepare("SELECT COUNT(*) AS count FROM sessions WHERE user_id = ?")
    .bind(userId)
    .first<{ count: number }>();
  return row?.count ?? 0;
}

async function expectError(
  response: Response,
  status: number,
  code: TErrorCode,
  message: string,
): Promise<void> {
  expect(response.status).toBe(status);
  expect(ZErrorEnvelope.parse(await response.json())).toEqual({ error: { code, message } });
}

type TSeed = {
  readonly user: TUser;
  readonly admin: TUser;
  readonly owner: TUser;
  readonly userToken: string;
  readonly adminToken: string;
  readonly ownerToken: string;
};

let seed: TSeed;

beforeAll(async () => {
  const user = await insertUser("user", "User One");
  const admin = await insertUser("admin", "Admin One");
  const owner = await insertUser("owner", "Owner One");
  seed = {
    user,
    admin,
    owner,
    userToken: (await create(db, user.id)).token,
    adminToken: (await create(db, admin.id)).token,
    ownerToken: (await create(db, owner.id)).token,
  };
});

describe("authMiddleware", () => {
  it("accepts a valid bearer token and attaches the user", async () => {
    const response = await request("/me", bearer(seed.userToken));

    expect(response.status).toBe(200);
    expect(await response.json()).toEqual({ user: seed.user });
  });

  it("accepts a case-insensitive bearer scheme", async () => {
    const response = await request("/me", { Authorization: `bearer ${seed.userToken}` });

    expect(response.status).toBe(200);
    expect(await response.json()).toEqual({ user: seed.user });
  });

  it("accepts a valid coon_session cookie", async () => {
    const response = await request("/me", { Cookie: `coon_session=${seed.adminToken}` });

    expect(response.status).toBe(200);
    expect(await response.json()).toEqual({ user: seed.admin });
  });

  it("prefers the cookie over the bearer header when both are present", async () => {
    const response = await request("/me", {
      Cookie: `coon_session=${seed.ownerToken}`,
      ...bearer(seed.userToken),
    });

    expect(response.status).toBe(200);
    expect(await response.json()).toEqual({ user: seed.owner });
  });

  it("rejects a request with no token", async () => {
    await expectError(await request("/me"), 401, "UNAUTHORIZED", "missing session");
    await expectError(
      await request("/me", { Authorization: `Basic ${seed.userToken}` }),
      401,
      "UNAUTHORIZED",
      "missing session",
    );
  });

  it("rejects an unknown token", async () => {
    await expectError(
      await request("/me", bearer("definitely-not-a-session-token")),
      401,
      "UNAUTHORIZED",
      "invalid session",
    );
  });

  it("rejects an expired session and deletes the stale row", async () => {
    const expiredUser = await insertUser("user", "Expired");
    const token = genToken();
    await db.insert(sessions).values({
      tokenHash: await hashToken(token),
      userId: expiredUser.id,
      createdAt: Date.now() - 2 * 86_400_000,
      expiresAt: Date.now() - 1,
    });
    expect(await countSessions(expiredUser.id)).toBe(1);

    await expectError(await request("/me", bearer(token)), 401, "UNAUTHORIZED", "session expired");
    expect(await countSessions(expiredUser.id)).toBe(0);
  });
});

/**
 * The e2e bypass token (plans/13-cli-testing.md) is an ordinary bearer
 * credential outside production — the harness seeds its session row — but must
 * be rejected in production even when that row exists. These tests build small
 * apps around two different env objects instead of the shared helper above.
 */
describe("authMiddleware e2e bypass guard", () => {
  const E2E_TOKEN = "e2e-token-0000000000000000000000";
  const e2eApp = new Hono<HonoAppEnv>();
  e2eApp.get("/me", authMiddleware(), (c) => c.json({ user: c.get("user") }));

  let e2eUser: TUser;

  beforeAll(async () => {
    e2eUser = await insertUser("user", "E2E");
    await db.insert(sessions).values({
      tokenHash: await hashToken(E2E_TOKEN),
      userId: e2eUser.id,
      createdAt: Date.now(),
      expiresAt: Date.now() + 86_400_000,
    });
  });

  function requestWithEnv(environment: string): Promise<Response> {
    return Promise.resolve(
      e2eApp.request(
        `${BASE}/me`,
        { headers: bearer(E2E_TOKEN) },
        { DB: env.DB, COON_E2E_ALLOW_TOKEN: E2E_TOKEN, ENVIRONMENT: environment },
      ),
    );
  }

  it("rejects the e2e token in production even though its session row exists", async () => {
    await expectError(await requestWithEnv("production"), 401, "UNAUTHORIZED", "invalid session");
  });

  it("lets the e2e token through the normal hash lookup outside production", async () => {
    const response = await requestWithEnv("development");

    expect(response.status).toBe(200);
    expect(await response.json()).toEqual({ user: e2eUser });
  });
});

describe("requireOwner", () => {
  it("lets the owner through", async () => {
    const response = await request("/owner", bearer(seed.ownerToken));

    expect(response.status).toBe(200);
    expect(await response.json()).toEqual({ ok: true });
  });

  it("rejects an admin", async () => {
    await expectError(
      await request("/owner", bearer(seed.adminToken)),
      403,
      "FORBIDDEN",
      "owner only",
    );
  });

  it("rejects a plain user", async () => {
    await expectError(
      await request("/owner", bearer(seed.userToken)),
      403,
      "FORBIDDEN",
      "owner only",
    );
  });

  it("returns 401 when auth middleware never ran", async () => {
    await expectError(
      await request("/owner-no-auth", bearer(seed.ownerToken)),
      401,
      "UNAUTHORIZED",
      "missing session",
    );
  });
});

describe("requireAdmin", () => {
  it("lets the owner through", async () => {
    const response = await request("/admin", bearer(seed.ownerToken));

    expect(response.status).toBe(200);
    expect(await response.json()).toEqual({ ok: true });
  });

  it("lets an admin through", async () => {
    const response = await request("/admin", bearer(seed.adminToken));

    expect(response.status).toBe(200);
    expect(await response.json()).toEqual({ ok: true });
  });

  it("rejects a plain user", async () => {
    await expectError(
      await request("/admin", bearer(seed.userToken)),
      403,
      "FORBIDDEN",
      "admin or owner required",
    );
  });
});
