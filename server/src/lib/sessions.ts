import { asc, eq, inArray, lt } from "drizzle-orm";
import type { TDb } from "../db/client";
import { sessions, users } from "../db/schema";
import type { TUser } from "../types";
import { genToken, hashToken } from "./crypto";

/** Hard session lifetime: 24h, absolute — no sliding renewal (plans/04-auth.md). */
const SESSION_TTL_MS = 86_400_000;

/** Max live sessions per user; creating one more evicts the oldest. */
const MAX_SESSIONS = 20;

/** A freshly minted session — the plaintext token is returned once, never stored. */
export type TCreatedSession = {
  readonly token: string;
  readonly expiresAt: number;
};

/**
 * Creates a session for `userId`: 32 random bytes returned to the client, the
 * SHA-256 hex stored as the primary key, expiry exactly 24h out. At most
 * `MAX_SESSIONS` rows per user survive — the oldest are deleted before the
 * insert, so a login can never exceed the cap (plans/04-auth.md).
 */
export async function create(db: TDb, userId: string): Promise<TCreatedSession> {
  const token = genToken();
  const now = Date.now();
  const expiresAt = now + SESSION_TTL_MS;

  const existing = await db
    .select({ tokenHash: sessions.tokenHash })
    .from(sessions)
    .where(eq(sessions.userId, userId))
    .orderBy(asc(sessions.createdAt));

  const overflow = existing.length - (MAX_SESSIONS - 1);
  if (overflow > 0) {
    const doomed = existing.slice(0, overflow).map((row) => row.tokenHash);
    await db.delete(sessions).where(inArray(sessions.tokenHash, doomed));
  }

  await db.insert(sessions).values({
    tokenHash: await hashToken(token),
    userId,
    createdAt: now,
    expiresAt,
  });

  return { token, expiresAt };
}

/**
 * Resolves a presented token to its user. Unknown tokens return `null`; an
 * expired row is deleted lazily and then treated as unknown (plans/02-data-model.md).
 */
export async function validate(db: TDb, token: string): Promise<TUser | null> {
  const tokenHash = await hashToken(token);

  const [row] = await db
    .select({
      tokenHash: sessions.tokenHash,
      expiresAt: sessions.expiresAt,
      id: users.id,
      email: users.email,
      githubLogin: users.githubLogin,
      name: users.name,
      role: users.role,
      createdAt: users.createdAt,
      updatedAt: users.updatedAt,
    })
    .from(sessions)
    .innerJoin(users, eq(sessions.userId, users.id))
    .where(eq(sessions.tokenHash, tokenHash))
    .limit(1);

  if (row === undefined) {
    return null;
  }

  if (row.expiresAt < Date.now()) {
    await db.delete(sessions).where(eq(sessions.tokenHash, row.tokenHash));
    return null;
  }

  return {
    id: row.id,
    email: row.email,
    githubLogin: row.githubLogin,
    name: row.name,
    role: row.role,
    createdAt: row.createdAt,
    updatedAt: row.updatedAt,
  };
}

/** Revokes every session of a user (slot deleted, admin demoted, passwordless logout-all). */
export async function revokeUser(db: TDb, userId: string): Promise<void> {
  await db.delete(sessions).where(eq(sessions.userId, userId));
}

/** Daily-cron sweep: drops every row whose absolute expiry has passed. */
export async function cleanupExpired(db: TDb): Promise<void> {
  await db.delete(sessions).where(lt(sessions.expiresAt, Date.now()));
}
