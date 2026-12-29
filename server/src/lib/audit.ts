import { and, desc, eq, gte, type SQL } from "drizzle-orm";
import { z } from "zod";
import type { TDb } from "../db/client";
import { auditLog, users } from "../db/schema";

/**
 * Audit log (plans/06-audit.md): append-only, one row per catalogued action.
 * Meta never carries env keys, env values, tokens or OAuth codes.
 */

/** Complete event catalog — the only actions the server may write. */
export const ZAuditAction = z.enum([
  "login",
  "logout",
  "slot.claimed",
  "slot.created",
  "slot.deleted",
  "slot.reset",
  "admin.created",
  "admin.demoted",
  "project.created",
  "project.deleted",
  "app.created",
  "app.deleted",
  "environment.created",
  "environment.deleted",
  "scope.set",
  "scope.deleted",
  "env.read",
  "env.write",
  "env.force_write",
  "slot.account_mismatch",
  "chat.room_created",
  "chat.room_closed",
]);

export type TAuditAction = z.infer<typeof ZAuditAction>;

/** Per-action metadata; schema per action lives in plans/06-audit.md. */
export const ZAuditMeta = z.record(z.string(), z.unknown());

export type TAuditMeta = z.infer<typeof ZAuditMeta>;

/** One audit row as an admin API response (plans/05-server-api.md). */
export const ZAuditEvent = z.object({
  id: z.string(),
  at: z.number(),
  actorEmail: z.string().nullable(),
  actorId: z.string(),
  action: ZAuditAction,
  projectId: z.string().nullable(),
  appId: z.string().nullable(),
  environmentId: z.string().nullable(),
  meta: ZAuditMeta.nullable(),
  ip: z.string().nullable(),
});

export type TAuditEvent = z.infer<typeof ZAuditEvent>;

/** Input for one append — written synchronously by the route that acted. */
export const ZAuditWrite = z.object({
  actorId: z.string(),
  action: ZAuditAction,
  projectId: z.string().optional(),
  appId: z.string().optional(),
  environmentId: z.string().optional(),
  meta: ZAuditMeta.optional(),
  ip: z.string().optional(),
  userAgent: z.string().optional(),
});

export type TAuditWrite = z.infer<typeof ZAuditWrite>;

/** Audit list filters; `limit` default 50, hard cap 200 (plans/05-server-api.md). */
export const ZAuditList = z.object({
  since: z.number().optional(),
  projectId: z.string().optional(),
  actorId: z.string().optional(),
  limit: z.number().int().optional(),
  offset: z.number().int().optional(),
});

export type TAuditList = z.infer<typeof ZAuditList>;

/** One page of audit events, newest first. */
export type TAuditPage = {
  readonly events: readonly TAuditEvent[];
  readonly nextOffset: number | null;
};

const DEFAULT_LIMIT = 50;
const MAX_LIMIT = 200;
const MAX_USER_AGENT = 200;

/**
 * Appends one audit row. Not best-effort: the caller's request fails if this
 * write fails — audit is part of the contract (plans/06-audit.md).
 */
export async function writeAudit(db: TDb, input: TAuditWrite): Promise<void> {
  await db.insert(auditLog).values({
    id: crypto.randomUUID(),
    at: Date.now(),
    actorId: input.actorId,
    action: input.action,
    projectId: input.projectId ?? null,
    appId: input.appId ?? null,
    environmentId: input.environmentId ?? null,
    meta: input.meta === undefined ? null : JSON.stringify(input.meta),
    ip: input.ip ?? null,
    userAgent: input.userAgent === undefined ? null : input.userAgent.slice(0, MAX_USER_AGENT),
  });
}

/**
 * Lists audit events newest-first for the admin API. `actorEmail` is joined from
 * `users` (null once the actor row is gone — audit rows outlive users).
 */
export async function listAudit(db: TDb, options: TAuditList): Promise<TAuditPage> {
  const limit = Math.min(Math.max(options.limit ?? DEFAULT_LIMIT, 1), MAX_LIMIT);
  const offset = Math.max(options.offset ?? 0, 0);

  const filters: SQL[] = [];
  if (options.since !== undefined) {
    filters.push(gte(auditLog.at, options.since));
  }
  if (options.projectId !== undefined) {
    filters.push(eq(auditLog.projectId, options.projectId));
  }
  if (options.actorId !== undefined) {
    filters.push(eq(auditLog.actorId, options.actorId));
  }

  const rows = await db
    .select({
      id: auditLog.id,
      at: auditLog.at,
      actorId: auditLog.actorId,
      actorEmail: users.email,
      action: auditLog.action,
      projectId: auditLog.projectId,
      appId: auditLog.appId,
      environmentId: auditLog.environmentId,
      meta: auditLog.meta,
      ip: auditLog.ip,
    })
    .from(auditLog)
    .leftJoin(users, eq(auditLog.actorId, users.id))
    .where(and(...filters))
    .orderBy(desc(auditLog.at))
    .limit(limit)
    .offset(offset);

  const events = rows.map((row) => ({
    id: row.id,
    at: row.at,
    actorEmail: row.actorEmail,
    actorId: row.actorId,
    action: ZAuditAction.parse(row.action),
    projectId: row.projectId,
    appId: row.appId,
    environmentId: row.environmentId,
    meta: parseMeta(row.meta),
    ip: row.ip,
  }));

  return {
    events,
    nextOffset: events.length === limit ? offset + limit : null,
  };
}

function parseMeta(raw: string | null): TAuditMeta | null {
  if (raw === null) {
    return null;
  }
  const meta: TAuditMeta = JSON.parse(raw);
  return meta;
}
