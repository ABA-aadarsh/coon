import { asc, eq, inArray } from "drizzle-orm";
import { type Context, Hono } from "hono";
import { getCookie } from "hono/cookie";
import { z } from "zod";
import type { TDb } from "../db/client";
import { getClient } from "../db/client";
import { projects, scopeApps, scopes, sessions } from "../db/schema";
import { writeAudit } from "../lib/audit";
import { hashToken } from "../lib/crypto";
import { authMiddleware, type HonoAppEnv } from "../middleware/auth";
import { ZId, ZUser } from "../types";

/**
 * Session routes (plans/05-server-api.md): `GET /api/v1/me` (identity + access
 * summary) and `POST /api/v1/auth/logout` (kill the presented session).
 */

const SESSION_COOKIE = "coon_session";

const BEARER_PATTERN = /^Bearer\s+(\S+)$/i;

/** One project's access for the caller; `appIds: []` means the whole project. */
export const ZMeScope = z.object({
  projectId: ZId,
  projectName: z.string(),
  canRead: z.boolean(),
  canWrite: z.boolean(),
  appIds: z.array(ZId),
});

export const ZMeResponse = z.object({
  user: ZUser,
  scopes: z.array(ZMeScope),
});

export type TMeResponse = z.infer<typeof ZMeResponse>;

const ZOkResponse = z.object({ ok: z.literal(true) });

type TMeScope = z.infer<typeof ZMeScope>;

export const meRouter = new Hono<HonoAppEnv>();

meRouter.get("/api/v1/me", authMiddleware(), async (c) => {
  const user = c.get("user");
  const db = getClient(c.env.DB);

  // Owner/admin bypass scopes entirely (plans/04-auth.md); their summary is empty.
  const summary = user.role === "user" ? await loadScopes(db, user.id) : [];
  return c.json(ZMeResponse.parse({ user, scopes: summary }));
});

meRouter.post("/api/v1/auth/logout", authMiddleware(), async (c) => {
  const user = c.get("user");
  const db = getClient(c.env.DB);

  const token = presentedToken(c);
  if (token !== null) {
    await db.delete(sessions).where(eq(sessions.tokenHash, await hashToken(token)));
  }

  await writeAudit(db, {
    actorId: user.id,
    action: "logout",
    ...requestMeta(c),
  });
  return c.json(ZOkResponse.parse({ ok: true }));
});

/** Scope rows of a regular user, joined with project names and per-app ids. */
async function loadScopes(db: TDb, userId: string): Promise<TMeScope[]> {
  const rows = await db
    .select({
      id: scopes.id,
      projectId: scopes.projectId,
      projectName: projects.name,
      canRead: scopes.canRead,
      canWrite: scopes.canWrite,
    })
    .from(scopes)
    .innerJoin(projects, eq(scopes.projectId, projects.id))
    .where(eq(scopes.userId, userId))
    .orderBy(asc(projects.name));

  if (rows.length === 0) {
    return [];
  }

  const appRows = await db
    .select({ scopeId: scopeApps.scopeId, appId: scopeApps.appId })
    .from(scopeApps)
    .where(
      inArray(
        scopeApps.scopeId,
        rows.map((row) => row.id),
      ),
    );

  const appsByScope = new Map<string, string[]>();
  for (const app of appRows) {
    const appIds = appsByScope.get(app.scopeId) ?? [];
    appIds.push(app.appId);
    appsByScope.set(app.scopeId, appIds);
  }

  return rows.map((row) => ({
    projectId: row.projectId,
    projectName: row.projectName,
    canRead: row.canRead,
    canWrite: row.canWrite,
    appIds: appsByScope.get(row.id) ?? [],
  }));
}

/**
 * Re-reads the presented token with the middleware's precedence — cookie first,
 * then bearer — so logout deletes exactly the session that authenticated the
 * request (plans/04-auth.md). Duplicated from `middleware/auth.ts` because its
 * extractor is module-private; keep the two in sync.
 */
function presentedToken(c: Context<HonoAppEnv>): string | null {
  const cookie = getCookie(c, SESSION_COOKIE);
  if (cookie !== undefined && cookie !== "") {
    return cookie;
  }

  const header = c.req.header("Authorization");
  if (header === undefined) {
    return null;
  }
  return BEARER_PATTERN.exec(header.trim())?.[1] ?? null;
}

/** Optional audit columns, omitted entirely when the header is absent. */
function requestMeta(c: Context<HonoAppEnv>): {
  readonly ip?: string;
  readonly userAgent?: string;
} {
  const ip = c.req.header("cf-connecting-ip");
  const userAgent = c.req.header("user-agent");
  const meta: { ip?: string; userAgent?: string } = {};
  if (ip !== undefined) {
    meta.ip = ip;
  }
  if (userAgent !== undefined) {
    meta.userAgent = userAgent;
  }
  return meta;
}
