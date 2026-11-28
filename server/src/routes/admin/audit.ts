import { type Context, Hono } from "hono";
import { z } from "zod";
import { getClient, type TDb } from "../../db/client";
import {
  listAudit,
  type TAuditAction,
  type TAuditMeta,
  type TAuditPage,
  type TAuditWrite,
  writeAudit,
  ZAuditEvent,
} from "../../lib/audit";
import { ERROR_STATUS, type TErrorEnvelope, validationError } from "../../lib/errors";
import { authMiddleware, type HonoAppEnv } from "../../middleware/auth";
import { requireAdmin } from "../../middleware/require-role";
import { ZId } from "../../types";

/**
 * Audit read endpoint plus the request plumbing every admin mutation shares:
 * one `recordAdminEvent` call per action keeps the catalog in plans/06-audit.md
 * enforced in one place (audit writes are part of the contract, not best-effort).
 */

/** Best-effort request context for audit rows (`ip` header, truncated UA). */
export type TAdminAuditContext = {
  readonly ip?: string | undefined;
  readonly userAgent?: string | undefined;
};

/** Columns an event may set; everything else stays NULL (plans/06-audit.md). */
export type TAdminAuditColumns = {
  readonly projectId?: string | undefined;
  readonly appId?: string | undefined;
  readonly environmentId?: string | undefined;
};

/** Reads the audit context from the request headers (plans/06-audit.md). */
export function auditContext(c: Context<HonoAppEnv>): TAdminAuditContext {
  return {
    ip: c.req.header("CF-Connecting-IP"),
    userAgent: c.req.header("User-Agent"),
  };
}

/** Appends exactly one audit row for an admin action that already succeeded. */
export async function recordAdminEvent(
  db: TDb,
  actorId: string,
  action: TAuditAction,
  meta: TAuditMeta,
  context: TAdminAuditContext,
  columns: TAdminAuditColumns = {},
): Promise<void> {
  const input: TAuditWrite = { actorId, action, meta };

  if (context.ip !== undefined) {
    input.ip = context.ip;
  }
  if (context.userAgent !== undefined) {
    input.userAgent = context.userAgent;
  }
  if (columns.projectId !== undefined) {
    input.projectId = columns.projectId;
  }
  if (columns.appId !== undefined) {
    input.appId = columns.appId;
  }
  if (columns.environmentId !== undefined) {
    input.environmentId = columns.environmentId;
  }

  await writeAudit(db, input);
}

/** Empty query values (`?userId=`) mean "no filter", not "match the empty id". */
const ZOptionalQueryId = z.preprocess(
  (value) => (value === "" ? undefined : value),
  ZId.optional(),
);

/**
 * `GET /api/v1/admin/audit` query. `limit` is intentionally unclamped here —
 * `listAudit` owns the default (50) and the hard cap (200), so `limit=201`
 * answers with 200 events instead of a validation error (plans/05-server-api.md).
 */
export const ZAuditQuery = z.object({
  since: z.coerce.number().int().optional(),
  projectId: ZOptionalQueryId,
  actorId: ZOptionalQueryId,
  limit: z.coerce.number().int().optional(),
  offset: z.coerce.number().int().min(0).optional(),
});

export type TAuditQuery = z.infer<typeof ZAuditQuery>;

export const ZAuditListResponse = z.object({
  events: z.array(ZAuditEvent),
  nextOffset: z.number().nullable(),
});

export type TAuditListResponse = z.infer<typeof ZAuditListResponse>;

/** One page of admin audit events, newest first (filtering/capping in `lib/audit.ts`). */
export async function listEvents(db: TDb, query: TAuditQuery): Promise<TAuditPage> {
  return listAudit(db, query);
}

/** zod issues -> the shared v1 `VALIDATION` envelope (plans/01-standards.md). */
function invalidQuery(error: z.ZodError): TErrorEnvelope {
  return validationError(
    error.issues.map((issue) => ({ path: issue.path.join("."), message: issue.message })),
  );
}

export const adminAuditRoutes = new Hono<HonoAppEnv>();

/**
 * Per-route middleware, not `.use("*")`: these routers mount at `/` and a
 * wildcard middleware would leak into every sibling router's requests.
 */
const guard = [authMiddleware(), requireAdmin()] as const;

adminAuditRoutes.get("/api/v1/admin/audit", ...guard, async (c) => {
  const parsed = ZAuditQuery.safeParse(c.req.query());
  if (!parsed.success) {
    return c.json(invalidQuery(parsed.error), ERROR_STATUS.VALIDATION);
  }

  const page = await listEvents(getClient(c.env.DB), parsed.data);
  return c.json(ZAuditListResponse.parse(page));
});
