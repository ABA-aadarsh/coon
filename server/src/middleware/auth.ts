import { eq } from "drizzle-orm";
import type { Context, MiddlewareHandler } from "hono";
import { getCookie } from "hono/cookie";
import { getClient } from "../db/client";
import { sessions, users } from "../db/schema";
import type { TWorkerEnv } from "../env";
import { hashToken } from "../lib/crypto";
import { ERROR_STATUS, errorResponse } from "../lib/errors";
import type { TUser } from "../types";

/**
 * Context shape for every authenticated route (plans/04-auth.md). Bindings are
 * the same `TWorkerEnv` the app is built with, so `c.env.DB` is typed; `user` is
 * set by `authMiddleware` and read with `c.get("user")`.
 */
export type HonoAppEnv = {
  Bindings: TWorkerEnv;
  Variables: { user: TUser };
};

/** Owner web UI cookie; it carries the same token as the bearer header. */
const SESSION_COOKIE = "coon_session";

const BEARER_PATTERN = /^Bearer\s+(\S+)$/i;

/** Response of a rejected request — short code only, never the presented token. */
function unauthorized(c: Context<HonoAppEnv>, message: string): Response {
  return c.json(errorResponse("UNAUTHORIZED", message), ERROR_STATUS.UNAUTHORIZED);
}

/** `Bearer <token>` with a case-insensitive scheme; anything else yields `null`. */
function bearerToken(header: string | undefined): string | null {
  if (header === undefined) {
    return null;
  }
  const match = BEARER_PATTERN.exec(header.trim());
  return match?.[1] ?? null;
}

/**
 * Cookie first, then `Authorization: Bearer` — when both are present the cookie
 * wins (plans/01-standards.md). An empty cookie falls through to the header.
 */
function extractToken(c: Context<HonoAppEnv>): string | null {
  const cookie = getCookie(c, SESSION_COOKIE);
  if (cookie !== undefined && cookie !== "") {
    return cookie;
  }
  return bearerToken(c.req.header("Authorization"));
}

/**
 * Resolves the presented session token to its user and attaches it as
 * `c.get("user")` (plans/04-auth.md).
 *
 * 1. No token → 401 `UNAUTHORIZED` "missing session".
 * 2. Unknown hash → 401 "invalid session".
 * 3. Expired row → delete it, then 401 "session expired".
 * 4. Valid → attach the user and continue.
 *
 * The token itself is never logged and never returned.
 */
export function authMiddleware(): MiddlewareHandler<HonoAppEnv> {
  return async (c, next) => {
    const token = extractToken(c);
    if (token === null) {
      return unauthorized(c, "missing session");
    }

    // Test-only e2e bypass guard (plans/13-cli-testing.md): the e2e harness
    // seeds a session row whose plaintext token is `COON_E2E_ALLOW_TOKEN` and
    // presents it like any other bearer credential. In production that token
    // must never authenticate — even with a matching row — so it is rejected
    // here, before the hash lookup. Outside production it simply flows through
    // the normal lookup below, which the harness pre-seeded.
    const e2eToken = c.env.COON_E2E_ALLOW_TOKEN;
    if (
      e2eToken !== undefined &&
      e2eToken !== "" &&
      token === e2eToken &&
      c.env.ENVIRONMENT === "production"
    ) {
      return unauthorized(c, "invalid session");
    }

    const db = getClient(c.env.DB);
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
      .where(eq(sessions.tokenHash, await hashToken(token)))
      .limit(1);

    if (row === undefined) {
      return unauthorized(c, "invalid session");
    }

    if (row.expiresAt < Date.now()) {
      await db.delete(sessions).where(eq(sessions.tokenHash, row.tokenHash));
      return unauthorized(c, "session expired");
    }

    const user: TUser = {
      id: row.id,
      email: row.email,
      githubLogin: row.githubLogin,
      name: row.name,
      role: row.role,
      createdAt: row.createdAt,
      updatedAt: row.updatedAt,
    };
    c.set("user", user);
    await next();
  };
}
