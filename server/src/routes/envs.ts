import { and, asc, eq, inArray, or, sql } from "drizzle-orm";
import { type Context, Hono } from "hono";
import { z } from "zod";
import { getClient, type TDb } from "../db/client";
import { apps, envDocs, environments, projects, scopes } from "../db/schema";
import { writeAudit } from "../lib/audit";
import { decryptDoc, encryptDoc } from "../lib/crypto";
import { ERROR_STATUS, errorResponse, type TFieldError, validationError } from "../lib/errors";
import { canRead, canWrite } from "../lib/scope";
import { authMiddleware, type HonoAppEnv } from "../middleware/auth";
import { type TUser, ZEnvMap, ZFileType, ZId } from "../types";

/**
 * Env access for authenticated users with scope, admins and the owner
 * (plans/05-server-api.md): the project list plus one document read/write per
 * (app, environment). Values only ever leave this file through `lib/crypto.ts`
 * and never appear in an error, a log line or audit meta.
 */

/** Path ids. Ids only — the CLI resolves names through `GET /projects`. */
const ZEnvPath = z.object({ projectId: ZId, appId: ZId, environmentId: ZId });

type TEnvPath = z.infer<typeof ZEnvPath>;

/** PUT body. `expectedRevision: 0` creates the document; `force` skips the check. */
export const ZEnvWrite = z.object({
  expectedRevision: z.number().int().min(0),
  values: ZEnvMap,
  force: z.boolean(),
});

export type TEnvWrite = z.infer<typeof ZEnvWrite>;

/** GET response. `updatedAt: null` means the document was never written. */
export const ZEnvReadResponse = z.object({
  revision: z.number().int().min(0),
  values: ZEnvMap,
  updatedAt: z.number().nullable(),
});

export type TEnvReadResponse = z.infer<typeof ZEnvReadResponse>;

/** PUT response: the new revision only, never the values back. */
export const ZEnvWriteResponse = z.object({ revision: z.number().int().min(1) });

export type TEnvWriteResponse = z.infer<typeof ZEnvWriteResponse>;

/** One project with its full app + environment lists (plans/05-server-api.md). */
const ZProjectAccess = z.object({
  id: ZId,
  name: z.string(),
  apps: z.array(z.object({ id: ZId, name: z.string() })),
  environments: z.array(z.object({ id: ZId, name: z.string(), fileType: ZFileType })),
});

export const ZProjectsResponse = z.object({ projects: z.array(ZProjectAccess) });

export type TProjectsResponse = z.infer<typeof ZProjectsResponse>;

/** Key version stored with every write; rotation is out of scope for v1. */
const KEY_ID = "k1";

/** Sentinel for a body that is not valid JSON at all. */
const INVALID_JSON = Symbol("invalid_json");

const ENV_PATH = "/api/v1/projects/:projectId/apps/:appId/envs/:environmentId";

/**
 * 422 wrapper over the shared `validationError` envelope: 01-standards.md
 * mandates `details` as an array of `{ path, message }` (plans/01-standards.md).
 */
function validationResponse(c: Context<HonoAppEnv>, fields: readonly TFieldError[]): Response {
  return c.json(validationError(fields), ERROR_STATUS.VALIDATION);
}

function fieldErrors(error: z.ZodError): TFieldError[] {
  return error.issues.map((issue) => ({ path: issue.path.join("."), message: issue.message }));
}

function notFound(c: Context<HonoAppEnv>): Response {
  return c.json(errorResponse("NOT_FOUND", "not found"), ERROR_STATUS.NOT_FOUND);
}

function forbidden(c: Context<HonoAppEnv>, message: string): Response {
  return c.json(errorResponse("FORBIDDEN", message), ERROR_STATUS.FORBIDDEN);
}

/** `c.req.json()` without letting malformed JSON become a 500. */
async function readJson(c: Context<HonoAppEnv>): Promise<unknown> {
  try {
    return await c.req.json();
  } catch {
    return INVALID_JSON;
  }
}

/** Audit columns `ip`/`user_agent` are optional, so absent headers stay absent. */
function auditContext(c: Context<HonoAppEnv>): { ip?: string; userAgent?: string } {
  const ip = c.req.header("CF-Connecting-IP");
  const userAgent = c.req.header("User-Agent");
  return {
    ...(ip === undefined ? {} : { ip }),
    ...(userAgent === undefined ? {} : { userAgent }),
  };
}

/** The (app, environment) pair identifies exactly one document row. */
function docWhere(appId: string, environmentId: string) {
  return and(eq(envDocs.appId, appId), eq(envDocs.environmentId, environmentId));
}

/** Current revision, or `undefined` when the document has never been written. */
async function readRevision(
  db: TDb,
  appId: string,
  environmentId: string,
): Promise<number | undefined> {
  const [doc] = await db
    .select({ revision: envDocs.revision })
    .from(envDocs)
    .where(docWhere(appId, environmentId))
    .limit(1);
  return doc?.revision;
}

/** Project, app and environment must all exist and line up (plans/05: 404 otherwise). */
async function targetExists(db: TDb, ids: TEnvPath): Promise<boolean> {
  const [project] = await db
    .select({ id: projects.id })
    .from(projects)
    .where(eq(projects.id, ids.projectId))
    .limit(1);
  if (project === undefined) {
    return false;
  }

  const [app] = await db
    .select({ id: apps.id })
    .from(apps)
    .where(and(eq(apps.id, ids.appId), eq(apps.projectId, ids.projectId)))
    .limit(1);
  if (app === undefined) {
    return false;
  }

  const [environment] = await db
    .select({ id: environments.id })
    .from(environments)
    .where(and(eq(environments.id, ids.environmentId), eq(environments.projectId, ids.projectId)))
    .limit(1);
  return environment !== undefined;
}

/** Reads and decrypts one document; a never-written doc is revision 0 with no values. */
async function readDoc(db: TDb, appId: string, environmentId: string): Promise<TEnvReadResponse> {
  const [doc] = await db
    .select({ revision: envDocs.revision, blob: envDocs.blob, updatedAt: envDocs.updatedAt })
    .from(envDocs)
    .where(docWhere(appId, environmentId))
    .limit(1);

  if (doc === undefined || doc.blob === null) {
    return { revision: 0, values: {}, updatedAt: null };
  }
  return { revision: doc.revision, values: await decryptDoc(doc.blob), updatedAt: doc.updatedAt };
}

type TWriteInput = {
  readonly appId: string;
  readonly environmentId: string;
  readonly expectedRevision: number;
  readonly values: Record<string, string>;
  readonly force: boolean;
  readonly userId: string;
};

type TWriteOutcome =
  | { readonly ok: true; readonly revision: number }
  | { readonly ok: false; readonly currentRevision: number };

/**
 * Applies one CAS write. The comparison and the write are the same statement:
 * the first-write insert no-ops on a concurrent create and the update matches on
 * `revision = expectedRevision`, so no read-then-write window exists.
 *
 * `force` skips the revision check by bumping whatever revision is stored; a
 * create that loses a race retries the bump once (bounded, never a blind overwrite).
 */
async function applyWrite(db: TDb, input: TWriteInput): Promise<TWriteOutcome> {
  const row = {
    blob: await encryptDoc(input.values),
    keyId: KEY_ID,
    updatedAt: Date.now(),
    updatedBy: input.userId,
  };

  const currentRevision = async (): Promise<number> =>
    (await readRevision(db, input.appId, input.environmentId)) ?? 0;

  const insertFirstWrite = async (): Promise<number | undefined> => {
    const [created] = await db
      .insert(envDocs)
      .values({
        id: crypto.randomUUID(),
        appId: input.appId,
        environmentId: input.environmentId,
        revision: 1,
        ...row,
      })
      .onConflictDoNothing()
      .returning({ revision: envDocs.revision });
    return created?.revision;
  };

  if (input.force) {
    for (let attempt = 0; attempt < 2; attempt += 1) {
      const [updated] = await db
        .update(envDocs)
        .set({ ...row, revision: sql`${envDocs.revision} + 1` })
        .where(docWhere(input.appId, input.environmentId))
        .returning({ revision: envDocs.revision });
      if (updated !== undefined) {
        return { ok: true, revision: updated.revision };
      }

      const createdRevision = await insertFirstWrite();
      if (createdRevision !== undefined) {
        return { ok: true, revision: createdRevision };
      }
    }
    return { ok: false, currentRevision: await currentRevision() };
  }

  if (input.expectedRevision === 0) {
    const createdRevision = await insertFirstWrite();
    if (createdRevision !== undefined) {
      return { ok: true, revision: createdRevision };
    }
    return { ok: false, currentRevision: await currentRevision() };
  }

  const [updated] = await db
    .update(envDocs)
    .set({ ...row, revision: input.expectedRevision + 1 })
    .where(
      and(docWhere(input.appId, input.environmentId), eq(envDocs.revision, input.expectedRevision)),
    )
    .returning({ revision: envDocs.revision });
  if (updated !== undefined) {
    return { ok: true, revision: updated.revision };
  }
  return { ok: false, currentRevision: await currentRevision() };
}

/** Projects a caller can touch: all for admin/owner, scoped ones for a user. */
async function visibleProjectIds(db: TDb, user: TUser): Promise<string[] | null> {
  if (user.role === "owner" || user.role === "admin") {
    return null;
  }
  const rows = await db
    .selectDistinct({ projectId: scopes.projectId })
    .from(scopes)
    .where(
      and(eq(scopes.userId, user.id), or(eq(scopes.canRead, true), eq(scopes.canWrite, true))),
    );
  return rows.map((row) => row.projectId);
}

/** Env access routes; mounted at `/` by the app (`index.ts`). */
export function envsRouter(): Hono<HonoAppEnv> {
  const router = new Hono<HonoAppEnv>();

  router.get("/api/v1/projects", authMiddleware(), async (c) => {
    const db = getClient(c.env.DB);
    const user = c.get("user");
    const visible = await visibleProjectIds(db, user);

    if (visible !== null && visible.length === 0) {
      return c.json(ZProjectsResponse.parse({ projects: [] }));
    }

    const projectRows =
      visible === null
        ? await db
            .select({ id: projects.id, name: projects.name })
            .from(projects)
            .orderBy(asc(projects.name))
        : await db
            .select({ id: projects.id, name: projects.name })
            .from(projects)
            .where(inArray(projects.id, visible))
            .orderBy(asc(projects.name));

    const projectIds = projectRows.map((row) => row.id);
    if (projectIds.length === 0) {
      return c.json(ZProjectsResponse.parse({ projects: [] }));
    }

    const appRows = await db
      .select({ id: apps.id, projectId: apps.projectId, name: apps.name })
      .from(apps)
      .where(inArray(apps.projectId, projectIds))
      .orderBy(asc(apps.name));

    const environmentRows = await db
      .select({
        id: environments.id,
        projectId: environments.projectId,
        name: environments.name,
        fileType: environments.fileType,
      })
      .from(environments)
      .where(inArray(environments.projectId, projectIds))
      .orderBy(asc(environments.name));

    const projectsOut = projectRows.map((project) => ({
      id: project.id,
      name: project.name,
      apps: appRows
        .filter((row) => row.projectId === project.id)
        .map((row) => ({ id: row.id, name: row.name })),
      environments: environmentRows
        .filter((row) => row.projectId === project.id)
        .map((row) => ({ id: row.id, name: row.name, fileType: row.fileType })),
    }));

    return c.json(ZProjectsResponse.parse({ projects: projectsOut }));
  });

  router.get(ENV_PATH, authMiddleware(), async (c) => {
    const params = ZEnvPath.safeParse(c.req.param());
    if (!params.success) {
      return validationResponse(c, fieldErrors(params.error));
    }

    const db = getClient(c.env.DB);
    const user = c.get("user");
    const ids = params.data;

    if (!(await targetExists(db, ids))) {
      return notFound(c);
    }
    if (!(await canRead(db, user, ids.projectId, ids.appId))) {
      return forbidden(c, "read scope required");
    }

    const doc = await readDoc(db, ids.appId, ids.environmentId);

    // Reads are audited by design, including reads of a never-written doc (plans/06-audit.md).
    await writeAudit(db, {
      actorId: user.id,
      action: "env.read",
      projectId: ids.projectId,
      appId: ids.appId,
      environmentId: ids.environmentId,
      meta: { revision: doc.revision },
      ...auditContext(c),
    });

    return c.json(ZEnvReadResponse.parse(doc));
  });

  router.put(ENV_PATH, authMiddleware(), async (c) => {
    const params = ZEnvPath.safeParse(c.req.param());
    if (!params.success) {
      return validationResponse(c, fieldErrors(params.error));
    }

    const raw: unknown = await readJson(c);
    if (raw === INVALID_JSON) {
      return validationResponse(c, [{ path: "", message: "invalid JSON body" }]);
    }
    const body = ZEnvWrite.safeParse(raw);
    if (!body.success) {
      return validationResponse(c, fieldErrors(body.error));
    }

    const db = getClient(c.env.DB);
    const user = c.get("user");
    const ids = params.data;

    if (!(await targetExists(db, ids))) {
      return notFound(c);
    }
    if (!(await canWrite(db, user, ids.projectId, ids.appId))) {
      return forbidden(c, "write scope required");
    }

    const outcome = await applyWrite(db, {
      appId: ids.appId,
      environmentId: ids.environmentId,
      expectedRevision: body.data.expectedRevision,
      values: body.data.values,
      force: body.data.force,
      userId: user.id,
    });

    if (!outcome.ok) {
      // Conflict details carry the revision only — values require read scope.
      return c.json(
        errorResponse("CONFLICT", "revision mismatch", {
          currentRevision: outcome.currentRevision,
        }),
        ERROR_STATUS.CONFLICT,
      );
    }

    await writeAudit(db, {
      actorId: user.id,
      action: body.data.force ? "env.force_write" : "env.write",
      projectId: ids.projectId,
      appId: ids.appId,
      environmentId: ids.environmentId,
      meta: { revision: outcome.revision, forced: body.data.force },
      ...auditContext(c),
    });

    return c.json(ZEnvWriteResponse.parse({ revision: outcome.revision }));
  });

  return router;
}
