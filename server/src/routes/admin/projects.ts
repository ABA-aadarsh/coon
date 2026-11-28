import { and, asc, eq, inArray } from "drizzle-orm";
import { Hono } from "hono";
import { z } from "zod";
import { getClient, type TDb } from "../../db/client";
import { apps, envDocs, environments, projects, scopeApps, scopes } from "../../db/schema";
import {
  ERROR_STATUS,
  errorResponse,
  type TErrorEnvelope,
  validationError,
} from "../../lib/errors";
import { authMiddleware, type HonoAppEnv } from "../../middleware/auth";
import { requireAdmin } from "../../middleware/require-role";
import {
  type TApp,
  type TEnvironment,
  type TProject,
  type TUser,
  ZApp,
  ZEnvironment,
  ZFileType,
  ZProject,
} from "../../types";
import { auditContext, recordAdminEvent, type TAdminAuditContext } from "./audit";

/**
 * Projects, apps and environments — admin/owner only (plans/04-auth.md).
 * D1 has no foreign keys, so the cascades in plans/02-data-model.md live here:
 * each delete removes its children explicitly and keeps audit rows, which
 * reference ids only. Every successful mutation writes exactly one audit row.
 */

/** Environment name rule from plans/02-data-model.md (`ZEnvironmentName`). */
export const ZEnvironmentName = z.string().regex(/^[a-z0-9][a-z0-9_-]{0,31}$/);

export const ZProjectListResponse = z.object({ projects: z.array(ZProject) });

export type TProjectListResponse = z.infer<typeof ZProjectListResponse>;

export const ZProjectCreate = z.object({ name: z.string().min(1).max(64) });

export type TProjectCreate = z.infer<typeof ZProjectCreate>;

export const ZAppCreate = z.object({ name: z.string().min(1).max(64) });

export type TAppCreate = z.infer<typeof ZAppCreate>;

export const ZEnvironmentCreate = z.object({ name: ZEnvironmentName, fileType: ZFileType });

export type TEnvironmentCreate = z.infer<typeof ZEnvironmentCreate>;

export const ZOkResponse = z.object({ ok: z.literal(true) });

/** A core-function failure: the ready-to-send envelope, status derived from its code. */
export type TProjectFailure = { readonly ok: false; readonly error: TErrorEnvelope };

export type TProjectCreateResult =
  | { readonly ok: true; readonly project: TProject }
  | TProjectFailure;

export type TAppCreateResult = { readonly ok: true; readonly app: TApp } | TProjectFailure;

export type TEnvironmentCreateResult =
  | { readonly ok: true; readonly environment: TEnvironment }
  | TProjectFailure;

export type TDeleteResult = { readonly ok: true } | TProjectFailure;

/** All projects, name order — the CLI resolves names to ids from this list. */
export async function listProjects(db: TDb): Promise<readonly TProject[]> {
  return await db
    .select({
      id: projects.id,
      name: projects.name,
      createdAt: projects.createdAt,
      updatedAt: projects.updatedAt,
    })
    .from(projects)
    .orderBy(asc(projects.name));
}

/** Creates a project. Names are unique server-wide, so a duplicate is a `CONFLICT`. */
export async function createProject(
  db: TDb,
  input: TProjectCreate,
  actor: TUser,
  context: TAdminAuditContext = {},
): Promise<TProjectCreateResult> {
  const [existing] = await db
    .select({ id: projects.id })
    .from(projects)
    .where(eq(projects.name, input.name))
    .limit(1);

  if (existing !== undefined) {
    return {
      ok: false,
      error: errorResponse("CONFLICT", "project name already exists", { reason: "name_exists" }),
    };
  }

  const at = Date.now();
  const project: TProject = {
    id: crypto.randomUUID(),
    name: input.name,
    createdAt: at,
    updatedAt: at,
  };

  await db.insert(projects).values({ ...project, createdBy: actor.id });

  await recordAdminEvent(db, actor.id, "project.created", { projectName: project.name }, context, {
    projectId: project.id,
  });

  return { ok: true, project };
}

/**
 * Deletes a project and its app-layer cascade: apps, environments, env_docs,
 * scopes and their scope_apps rows (plans/02-data-model.md). Audit rows survive.
 */
export async function deleteProject(
  db: TDb,
  projectId: string,
  actor: TUser,
  context: TAdminAuditContext = {},
): Promise<TDeleteResult> {
  const [project] = await db.select().from(projects).where(eq(projects.id, projectId)).limit(1);

  if (project === undefined) {
    return { ok: false, error: errorResponse("NOT_FOUND", "project not found") };
  }

  const projectAppIds = (
    await db.select({ id: apps.id }).from(apps).where(eq(apps.projectId, projectId))
  ).map((row) => row.id);
  const projectEnvIds = (
    await db
      .select({ id: environments.id })
      .from(environments)
      .where(eq(environments.projectId, projectId))
  ).map((row) => row.id);
  const projectScopeIds = (
    await db.select({ id: scopes.id }).from(scopes).where(eq(scopes.projectId, projectId))
  ).map((row) => row.id);

  if (projectAppIds.length > 0) {
    await db.delete(envDocs).where(inArray(envDocs.appId, projectAppIds));
    await db.delete(scopeApps).where(inArray(scopeApps.appId, projectAppIds));
  }
  if (projectEnvIds.length > 0) {
    await db.delete(envDocs).where(inArray(envDocs.environmentId, projectEnvIds));
  }
  if (projectScopeIds.length > 0) {
    await db.delete(scopeApps).where(inArray(scopeApps.scopeId, projectScopeIds));
  }

  await db.delete(scopes).where(eq(scopes.projectId, projectId));
  await db.delete(environments).where(eq(environments.projectId, projectId));
  await db.delete(apps).where(eq(apps.projectId, projectId));
  await db.delete(projects).where(eq(projects.id, projectId));

  await recordAdminEvent(db, actor.id, "project.deleted", { projectName: project.name }, context, {
    projectId: project.id,
  });

  return { ok: true };
}

/** Creates an app inside an existing project; names are unique per project. */
export async function createApp(
  db: TDb,
  projectId: string,
  input: TAppCreate,
  actor: TUser,
  context: TAdminAuditContext = {},
): Promise<TAppCreateResult> {
  const [project] = await db
    .select({ id: projects.id })
    .from(projects)
    .where(eq(projects.id, projectId))
    .limit(1);

  if (project === undefined) {
    return { ok: false, error: errorResponse("NOT_FOUND", "project not found") };
  }

  const [existing] = await db
    .select({ id: apps.id })
    .from(apps)
    .where(and(eq(apps.projectId, projectId), eq(apps.name, input.name)))
    .limit(1);

  if (existing !== undefined) {
    return {
      ok: false,
      error: errorResponse("CONFLICT", "app name already exists", { reason: "name_exists" }),
    };
  }

  const at = Date.now();
  const app: TApp = {
    id: crypto.randomUUID(),
    projectId,
    name: input.name,
    createdAt: at,
    updatedAt: at,
  };

  await db.insert(apps).values(app);

  await recordAdminEvent(db, actor.id, "app.created", { projectId, appName: app.name }, context, {
    projectId,
    appId: app.id,
  });

  return { ok: true, app };
}

/**
 * Deletes an app of the project. A mismatched project/app pair is a `404`
 * (plans/05-server-api.md: admin routes double-check parentage). Cascade:
 * env_docs + scope_apps rows referencing the app.
 */
export async function deleteApp(
  db: TDb,
  projectId: string,
  appId: string,
  actor: TUser,
  context: TAdminAuditContext = {},
): Promise<TDeleteResult> {
  const [app] = await db
    .select()
    .from(apps)
    .where(and(eq(apps.id, appId), eq(apps.projectId, projectId)))
    .limit(1);

  if (app === undefined) {
    return { ok: false, error: errorResponse("NOT_FOUND", "app not found") };
  }

  await db.delete(envDocs).where(eq(envDocs.appId, appId));
  await db.delete(scopeApps).where(eq(scopeApps.appId, appId));
  await db.delete(apps).where(eq(apps.id, appId));

  await recordAdminEvent(db, actor.id, "app.deleted", { projectId, appName: app.name }, context, {
    projectId,
    appId,
  });

  return { ok: true };
}

/** Creates an environment inside an existing project; names are unique per project. */
export async function createEnvironment(
  db: TDb,
  projectId: string,
  input: TEnvironmentCreate,
  actor: TUser,
  context: TAdminAuditContext = {},
): Promise<TEnvironmentCreateResult> {
  const [project] = await db
    .select({ id: projects.id })
    .from(projects)
    .where(eq(projects.id, projectId))
    .limit(1);

  if (project === undefined) {
    return { ok: false, error: errorResponse("NOT_FOUND", "project not found") };
  }

  const [existing] = await db
    .select({ id: environments.id })
    .from(environments)
    .where(and(eq(environments.projectId, projectId), eq(environments.name, input.name)))
    .limit(1);

  if (existing !== undefined) {
    return {
      ok: false,
      error: errorResponse("CONFLICT", "environment name already exists", {
        reason: "name_exists",
      }),
    };
  }

  const at = Date.now();
  const environment: TEnvironment = {
    id: crypto.randomUUID(),
    projectId,
    name: input.name,
    fileType: input.fileType,
    createdAt: at,
    updatedAt: at,
  };

  await db.insert(environments).values(environment);

  await recordAdminEvent(
    db,
    actor.id,
    "environment.created",
    { projectId, envName: environment.name, fileType: environment.fileType },
    context,
    { projectId, environmentId: environment.id },
  );

  return { ok: true, environment };
}

/** Deletes an environment of the project; cascade: its env_docs rows. */
export async function deleteEnvironment(
  db: TDb,
  projectId: string,
  environmentId: string,
  actor: TUser,
  context: TAdminAuditContext = {},
): Promise<TDeleteResult> {
  const [environment] = await db
    .select()
    .from(environments)
    .where(and(eq(environments.id, environmentId), eq(environments.projectId, projectId)))
    .limit(1);

  if (environment === undefined) {
    return { ok: false, error: errorResponse("NOT_FOUND", "environment not found") };
  }

  await db.delete(envDocs).where(eq(envDocs.environmentId, environmentId));
  await db.delete(environments).where(eq(environments.id, environmentId));

  await recordAdminEvent(
    db,
    actor.id,
    "environment.deleted",
    { projectId, envName: environment.name },
    context,
    { projectId, environmentId },
  );

  return { ok: true };
}

/** zod issues -> the shared v1 `VALIDATION` envelope (plans/01-standards.md). */
function invalidBody(error: z.ZodError): TErrorEnvelope {
  return validationError(
    error.issues.map((issue) => ({ path: issue.path.join("."), message: issue.message })),
  );
}

export const adminProjectsRoutes = new Hono<HonoAppEnv>();

/**
 * Per-route middleware, not `.use("*")`: these routers mount at `/` and a
 * wildcard middleware would leak into every sibling router's requests.
 */
const guard = [authMiddleware(), requireAdmin()] as const;

adminProjectsRoutes.get("/api/v1/admin/projects", ...guard, async (c) => {
  const projects = await listProjects(getClient(c.env.DB));
  return c.json(ZProjectListResponse.parse({ projects }));
});

adminProjectsRoutes.post("/api/v1/admin/projects", ...guard, async (c) => {
  const parsed = ZProjectCreate.safeParse(await c.req.json().catch(() => undefined));
  if (!parsed.success) {
    return c.json(invalidBody(parsed.error), ERROR_STATUS.VALIDATION);
  }

  const result = await createProject(
    getClient(c.env.DB),
    parsed.data,
    c.get("user"),
    auditContext(c),
  );
  if (!result.ok) {
    return c.json(result.error, ERROR_STATUS[result.error.error.code]);
  }

  return c.json(ZProject.parse(result.project), 201);
});

adminProjectsRoutes.delete("/api/v1/admin/projects/:projectId", ...guard, async (c) => {
  const result = await deleteProject(
    getClient(c.env.DB),
    c.req.param("projectId"),
    c.get("user"),
    auditContext(c),
  );
  if (!result.ok) {
    return c.json(result.error, ERROR_STATUS[result.error.error.code]);
  }

  return c.json(ZOkResponse.parse({ ok: true }));
});

adminProjectsRoutes.post("/api/v1/admin/projects/:projectId/apps", ...guard, async (c) => {
  const parsed = ZAppCreate.safeParse(await c.req.json().catch(() => undefined));
  if (!parsed.success) {
    return c.json(invalidBody(parsed.error), ERROR_STATUS.VALIDATION);
  }

  const result = await createApp(
    getClient(c.env.DB),
    c.req.param("projectId"),
    parsed.data,
    c.get("user"),
    auditContext(c),
  );
  if (!result.ok) {
    return c.json(result.error, ERROR_STATUS[result.error.error.code]);
  }

  return c.json(ZApp.parse(result.app), 201);
});

adminProjectsRoutes.delete("/api/v1/admin/projects/:projectId/apps/:appId", ...guard, async (c) => {
  const result = await deleteApp(
    getClient(c.env.DB),
    c.req.param("projectId"),
    c.req.param("appId"),
    c.get("user"),
    auditContext(c),
  );
  if (!result.ok) {
    return c.json(result.error, ERROR_STATUS[result.error.error.code]);
  }

  return c.json(ZOkResponse.parse({ ok: true }));
});

adminProjectsRoutes.post("/api/v1/admin/projects/:projectId/environments", ...guard, async (c) => {
  const parsed = ZEnvironmentCreate.safeParse(await c.req.json().catch(() => undefined));
  if (!parsed.success) {
    return c.json(invalidBody(parsed.error), ERROR_STATUS.VALIDATION);
  }

  const result = await createEnvironment(
    getClient(c.env.DB),
    c.req.param("projectId"),
    parsed.data,
    c.get("user"),
    auditContext(c),
  );
  if (!result.ok) {
    return c.json(result.error, ERROR_STATUS[result.error.error.code]);
  }

  return c.json(ZEnvironment.parse(result.environment), 201);
});

adminProjectsRoutes.delete(
  "/api/v1/admin/projects/:projectId/environments/:environmentId",
  ...guard,
  async (c) => {
    const result = await deleteEnvironment(
      getClient(c.env.DB),
      c.req.param("projectId"),
      c.req.param("environmentId"),
      c.get("user"),
      auditContext(c),
    );
    if (!result.ok) {
      return c.json(result.error, ERROR_STATUS[result.error.error.code]);
    }

    return c.json(ZOkResponse.parse({ ok: true }));
  },
);
