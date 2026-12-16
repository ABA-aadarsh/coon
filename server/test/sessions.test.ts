import { applyD1Migrations, env } from "cloudflare:test";
import { beforeAll, describe, expect, it } from "vitest";
import { getClient } from "../src/db/client";
import { users } from "../src/db/schema";
import { hashToken } from "../src/lib/crypto";
import { cleanupExpired, create, revokeUser, validate } from "../src/lib/sessions";

/**
 * Sessions use the real D1 schema and the real SHA-256 token hashing; they never
 * touch the master key, so this file does not call `initCrypto`
 * (plans/12-server-testing.md).
 */
beforeAll(async () => {
  await applyD1Migrations(env.DB, env.TEST_MIGRATIONS);
});

const db = getClient(env.DB);

const SESSION_TTL_MS = 86_400_000;

async function insertUser(role: "owner" | "admin" | "user" = "user"): Promise<string> {
  const id = crypto.randomUUID();
  const now = Date.now();
  await db.insert(users).values({
    id,
    email: `${id}@sessions.test`,
    githubId: null,
    name: "Session Tester",
    role,
    createdAt: now,
    updatedAt: now,
  });
  return id;
}

async function countSessionsFor(userId: string): Promise<number> {
  const row = await env.DB.prepare("SELECT COUNT(*) AS count FROM sessions WHERE user_id = ?")
    .bind(userId)
    .first<{ count: number }>();
  return row?.count ?? 0;
}

async function sessionRow(
  token: string,
): Promise<{ created_at: number; expires_at: number } | null> {
  return env.DB.prepare("SELECT created_at, expires_at FROM sessions WHERE token_hash = ?")
    .bind(await hashToken(token))
    .first<{ created_at: number; expires_at: number }>();
}

describe("create", () => {
  it("mints a 43-char token stored as a SHA-256 hash with a 24h expiry", async () => {
    const userId = await insertUser();
    const { token, expiresAt } = await create(db, userId);

    expect(token).toHaveLength(43);
    expect(token).toMatch(/^[A-Za-z0-9_-]+$/);

    const row = await sessionRow(token);
    if (row === null) {
      throw new Error("session row was not inserted");
    }
    expect(row.expires_at - row.created_at).toBe(SESSION_TTL_MS);
    expect(expiresAt).toBe(row.expires_at);
    expect(await countSessionsFor(userId)).toBe(1);
  });

  it("evicts the oldest session when a user exceeds 20", async () => {
    const userId = await insertUser();
    const first = await create(db, userId);
    const others = [first];
    for (let index = 0; index < 19; index += 1) {
      others.push(await create(db, userId));
    }

    // `Date.now()` can repeat within one ms; pin monotonically increasing
    // `created_at` values so "oldest" is unambiguous.
    const hashes = await Promise.all(others.map((session) => hashToken(session.token)));
    const pinOrder = hashes.map((tokenHash, index) =>
      env.DB.prepare("UPDATE sessions SET created_at = ? WHERE token_hash = ?").bind(
        index + 1,
        tokenHash,
      ),
    );
    await env.DB.batch(pinOrder);

    const newest = await create(db, userId);

    expect(await countSessionsFor(userId)).toBe(20);
    await expect(validate(db, first.token)).resolves.toBeNull();
    await expect(validate(db, newest.token)).resolves.not.toBeNull();
  });
});

describe("validate", () => {
  it("resolves a live token to its user", async () => {
    const userId = await insertUser();
    const { token } = await create(db, userId);

    const user = await validate(db, token);
    if (user === null) {
      throw new Error("expected a user for a live session");
    }
    expect(user).toEqual({
      id: userId,
      email: `${userId}@sessions.test`,
      githubLogin: null,
      name: "Session Tester",
      role: "user",
      createdAt: expect.any(Number),
      updatedAt: expect.any(Number),
    });
  });

  it("returns null and deletes an expired row", async () => {
    const userId = await insertUser();
    const { token } = await create(db, userId);
    await env.DB.prepare("UPDATE sessions SET expires_at = ? WHERE user_id = ?")
      .bind(Date.now() - 1, userId)
      .run();

    await expect(validate(db, token)).resolves.toBeNull();
    expect(await countSessionsFor(userId)).toBe(0);
  });

  it("returns null for an unknown token", async () => {
    await expect(validate(db, "definitely-not-a-session-token")).resolves.toBeNull();
  });
});

describe("revokeUser", () => {
  it("deletes every session of the user", async () => {
    const userId = await insertUser();
    const first = await create(db, userId);
    const second = await create(db, userId);

    await revokeUser(db, userId);

    expect(await countSessionsFor(userId)).toBe(0);
    await expect(validate(db, first.token)).resolves.toBeNull();
    await expect(validate(db, second.token)).resolves.toBeNull();
  });
});

describe("cleanupExpired", () => {
  it("removes expired rows only", async () => {
    const expiredUser = await insertUser();
    const liveUser = await insertUser();
    const expired = await create(db, expiredUser);
    const live = await create(db, liveUser);

    await env.DB.prepare("UPDATE sessions SET expires_at = ? WHERE user_id = ?")
      .bind(Date.now() - 1, expiredUser)
      .run();

    await cleanupExpired(db);

    await expect(validate(db, expired.token)).resolves.toBeNull();
    await expect(validate(db, live.token)).resolves.not.toBeNull();
  });
});
