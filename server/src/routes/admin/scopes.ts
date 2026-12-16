import { and, asc, eq, inArray, type SQL } from "drizzle-orm";
import { Hono } from "hono";
import { z } from "zod";
import { getClient, type TDb } from "../../db/client";
import { apps, projects, scopeApps, scopes, users } from "../../db/schema";
import {
  ERROR_STATUS,
  errorResponse,
  type TErrorEnvelope,
  validationError,
} from "../../lib/errors";
import { authMiddleware, type HonoAppEnv } from "../../middleware/auth";
import { requireAdmin } from "../../middleware/require-role";
import { type TScope, type TUser, ZEmail, ZGithubLogin, ZId, ZScope } from "../../types";
import { auditContext, recordAdminEvent, type TAdminAuditContext } from "./audit";

/**
 * Scope (per-user project ACL) administration — admin/owner only
 * (plans/04-auth.md). `scope_apps` rows narrow a scope to listed apps; an empty
 * set means the whole project, including apps created later. Setting a scope is
 * an upsert (unique `(user_id, project_id)`) and replaces the app set wholesale.
 */

/** A scope row plus the joined names the admin UI renders (plans/05-server-api.md). */
export const ZScopeWithNames = ZScope.extend({
  userEmail: ZEmail.nullable(),
  userLogin: ZGithubLogin.nullable(),
  projectName: z.string(),
});

export type TScopeWithNames = z.infer<typeof ZScopeWithNames>;

export const ZScopeListResponse = z.object({ scopes: z.array(ZScopeWithNames) });

export type TScopeListResponse = z.infer<typeof ZScopeListResponse>;

/** Empty query values (`?userId=`) mean "no filter", not "match the empty id". */
const ZOptionalQueryId = z.preprocess(
  (value) => (value === "" ? undefined : value),
  ZId.optional(),
);

/** `GET /api/v1/admin/scopes?userId=&projectId=` — both filters optional. */
export const ZScopeQuery = z.object({
  userId: ZOptionalQueryId,
  projectId: ZOptionalQueryId,
});

export type TScopeQuery = z.infer<typeof ZScopeQuery>;

/** Body of `PUT /api/v1/admin/scopes` (upsert). */
export const ZScopeSet = z.object({
  userId: ZId,
  projectId: ZId,
  canRead: z.boolean(),
  canWrite: z.boolean(),
  appIds: z.array(ZId),
});

export type TScopeSet = z.infer<typeof ZScopeSet>;

export const ZOkResponse = z.object({ ok: z.literal(true) });

/** A core-function failure: the ready-to-send envelope, status derived from its code. */
export type TScopeFailure = { readonly ok: false; readonly error: TErrorEnvelope };

export type TScopeSetResult = { readonly ok: true; readonly scope: TScope } | TScopeFailure;

export type TScopeDeleteResult = { readonly ok: true } | TScopeFailure;

/** Lists scopes with user email + project name, optionally filtered. */
export async function listScopes(db: TDb, query: TScopeQuery): Promise<readonly TScopeWithNames[]> {
  const filters: SQL[] = [];
  if (query.userId !== undefined) {
    filters.push(eq(scopes.userId, query.userId));
  }
  if (query.projectId !== undefined) {
    filters.push(eq(scopes.projectId, query.projectId));
  }

  const rows = await db
    .select({
      id: scopes.id,
      userId: scopes.userId,
      projectId: scopes.projectId,
      canRead: scopes.canRead,
      canWrite: scopes.canWrite,
      createdAt: scopes.createdAt,
      updatedAt: scopes.updatedAt,
      userEmail: users.email,
      userLogin: users.githubLogin,
      projectName: projects.name,
    })
    .from(scopes)
    .innerJoin(users, eq(scopes.userId, users.id))
    .innerJoin(projects, eq(scopes.projectId, projects.id))
    .where(and(...filters))
    .orderBy(asc(scopes.createdAt));

  const appIdsByScope = await loadScopeAppIds(
    db,
    rows.map((row) => row.id),
  );

  return rows.map((row) => ({
    id: row.id,
    userId: row.userId,
    projectId: row.projectId,
    canRead: row.canRead,
    canWrite: row.canWrite,
    appIds: appIdsByScope.get(row.id) ?? [],
    createdAt: row.createdAt,
    updatedAt: row.updatedAt,
    userEmail: row.userEmail,
    userLogin: row.userLogin,
    projectName: row.projectName,
  }));
}

/** One query for every scope's app set, grouped into a map. */
async function loadScopeAppIds(
  db: TDb,
  scopeIds: readonly string[],
): Promise<ReadonlyMap<string, string[]>> {
  const byScope = new Map<string, string[]>();
  if (scopeIds.length === 0) {
    return byScope;
  }

  const rows = await db
    .select({ scopeId: scopeApps.scopeId, appId: scopeApps.appId })
    .from(scopeApps)
    .where(inArray(scopeApps.scopeId, [...scopeIds]))
    .orderBy(asc(scopeApps.scopeId), asc(scopeApps.appId));

  for (const row of rows) {
    const list = byScope.get(row.scopeId);
    if (list === undefined) {
      byScope.set(row.scopeId, [row.appId]);
    } else {
      list.push(row.appId);
    }
  }

  return byScope;
}

/**
 * Upserts a scope for a claimed-able target and replaces its app set.
 * Refusals (plans/05-server-api.md): scoping the owner or an admin (and any
 * unknown user) is `422 not_scopable`; an app id outside the project is `422`;
 * an unknown project is `404`. `appIds: []` = whole project.
 */
export async function setScope(
  db: TDb,
  input: TScopeSet,
  actor: TUser,
  context: TAdminAuditContext = {},
): Promise<TScopeSetResult> {
  const [target] = await db.select().from(users).where(eq(users.id, input.userId)).limit(1);

  if (target === undefined || target.role !== "user") {
    return {
      ok: false,
      error: errorResponse("VALIDATION", "target user cannot be scoped", {
        reason: "not_scopable",
      }),
    };
  }

  const [project] = await db
    .select({ id: projects.id })
    .from(projects)
    .where(eq(projects.id, input.projectId))
    .limit(1);

  if (project === undefined) {
    return { ok: false, error: errorResponse("NOT_FOUND", "project not found") };
  }

  const appIds = [...new Set(input.appIds)];
  if (appIds.length > 0) {
    const found = await db
      .select({ id: apps.id })
      .from(apps)
      .where(and(eq(apps.projectId, input.projectId), inArray(apps.id, appIds)));

    if (found.length !== appIds.length) {
      return {
        ok: false,
        error: errorResponse("VALIDATION", "appIds must belong to the project", {
          reason: "app_not_in_project",
        }),
      };
    }
  }

  const [existing] = await db
    .select()
    .from(scopes)
    .where(and(eq(scopes.userId, input.userId), eq(scopes.projectId, input.projectId)))
    .limit(1);

  const at = Date.now();
  const scope: TScope = {
    id: existing?.id ?? crypto.randomUUID(),
    userId: input.userId,
    projectId: input.projectId,
    canRead: input.canRead,
    canWrite: input.canWrite,
    appIds,
    createdAt: existing?.createdAt ?? at,
    updatedAt: at,
  };

  if (existing === undefined) {
    await db.insert(scopes).values({
      id: scope.id,
      userId: scope.userId,
      projectId: scope.projectId,
      canRead: scope.canRead,
      canWrite: scope.canWrite,
      createdAt: scope.createdAt,
      updatedAt: scope.updatedAt,
    });
  } else {
    await db
      .update(scopes)
      .set({ canRead: input.canRead, canWrite: input.canWrite, updatedAt: at })
      .where(eq(scopes.id, scope.id));
  }

  await db.delete(scopeApps).where(eq(scopeApps.scopeId, scope.id));
  if (appIds.length > 0) {
    await db.insert(scopeApps).values(appIds.map((appId) => ({ scopeId: scope.id, appId })));
  }

  await recordAdminEvent(
    db,
    actor.id,
    "scope.set",
    {
      projectId: scope.projectId,
      ...targetMeta(target.id, target),
      canRead: scope.canRead,
      canWrite: scope.canWrite,
      appIds: scope.appIds,
    },
    context,
  );

  return { ok: true, scope };
}

/** Removes a scope row and its scope_apps rows; audit row carries the names. */
export async function deleteScope(
  db: TDb,
  scopeId: string,
  actor: TUser,
  context: TAdminAuditContext = {},
): Promise<TScopeDeleteResult> {
  const [scope] = await db.select().from(scopes).where(eq(scopes.id, scopeId)).limit(1);

  if (scope === undefined) {
    return { ok: false, error: errorResponse("NOT_FOUND", "scope not found") };
  }

  const [target] = await db
    .select({ email: users.email, githubLogin: users.githubLogin })
    .from(users)
    .where(eq(users.id, scope.userId))
    .limit(1);

  await db.delete(scopeApps).where(eq(scopeApps.scopeId, scopeId));
  await db.delete(scopes).where(eq(scopes.id, scopeId));

  await recordAdminEvent(
    db,
    actor.id,
    "scope.deleted",
    {
      projectId: scope.projectId,
      ...targetMeta(scope.userId, target),
    },
    context,
  );

  return { ok: true };
}

/** Audit meta for a scoped target: only the identity fields present. */
function targetMeta(
  userId: string,
  target: { readonly email: string | null; readonly githubLogin: string | null } | undefined,
): Record<string, string> {
  const meta: Record<string, string> = { targetUserId: userId };
  if (target?.email != null) {
    meta.targetEmail = target.email;
  }
  if (target?.githubLogin != null) {
    meta.targetLogin = target.githubLogin;
  }
  return meta;
}

/** zod issues -> the shared v1 `VALIDATION` envelope (plans/01-standards.md). */
function invalidRequest(error: z.ZodError): TErrorEnvelope {
  return validationError(
    error.issues.map((issue) => ({ path: issue.path.join("."), message: issue.message })),
  );
}

export const adminScopesRoutes = new Hono<HonoAppEnv>();

/**
 * Per-route middleware, not `.use("*")`: these routers mount at `/` and a
 * wildcard middleware would leak into every sibling router's requests.
 */
const guard = [authMiddleware(), requireAdmin()] as const;

adminScopesRoutes.get("/api/v1/admin/scopes", ...guard, async (c) => {
  const parsed = ZScopeQuery.safeParse(c.req.query());
  if (!parsed.success) {
    return c.json(invalidRequest(parsed.error), ERROR_STATUS.VALIDATION);
  }

  const views = await listScopes(getClient(c.env.DB), parsed.data);
  return c.json(ZScopeListResponse.parse({ scopes: views }));
});

adminScopesRoutes.put("/api/v1/admin/scopes", ...guard, async (c) => {
  const parsed = ZScopeSet.safeParse(await c.req.json().catch(() => undefined));
  if (!parsed.success) {
    return c.json(invalidRequest(parsed.error), ERROR_STATUS.VALIDATION);
  }

  const result = await setScope(getClient(c.env.DB), parsed.data, c.get("user"), auditContext(c));
  if (!result.ok) {
    return c.json(result.error, ERROR_STATUS[result.error.error.code]);
  }

  return c.json(ZScope.parse(result.scope));
});

adminScopesRoutes.delete("/api/v1/admin/scopes/:scopeId", ...guard, async (c) => {
  const result = await deleteScope(
    getClient(c.env.DB),
    c.req.param("scopeId"),
    c.get("user"),
    auditContext(c),
  );
  if (!result.ok) {
    return c.json(result.error, ERROR_STATUS[result.error.error.code]);
  }

  return c.json(ZOkResponse.parse({ ok: true }));
});
