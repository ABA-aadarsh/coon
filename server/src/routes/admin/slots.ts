import { asc, eq, inArray } from "drizzle-orm";
import { Hono } from "hono";
import { z } from "zod";
import { getClient, type TDb } from "../../db/client";
import { scopeApps, scopes, users } from "../../db/schema";
import {
  ERROR_STATUS,
  errorResponse,
  type TErrorEnvelope,
  validationError,
} from "../../lib/errors";
import { revokeUser } from "../../lib/sessions";
import { authMiddleware, type HonoAppEnv } from "../../middleware/auth";
import { requireAdmin } from "../../middleware/require-role";
import { type TUser, ZEmail, ZId, ZRole, ZUser } from "../../types";
import { auditContext, recordAdminEvent, type TAdminAuditContext } from "./audit";

/**
 * Slots — users created ahead of their first login (plans/04-auth.md).
 * `google_sub = NULL` marks an unclaimed slot; the first successful OAuth login
 * binds it. Owner rows are immutable: no delete, no reset.
 *
 * Every write emits exactly one audit row (plans/06-audit.md) and the router
 * handlers below are thin mappers over the exported core functions, so the
 * phase-4 owner UI reuses them with form input instead of JSON.
 */

/** One row of `GET /api/v1/admin/slots`; `claimed` = `google_sub !== null`. */
export const ZSlot = z.object({
  id: ZId,
  email: ZEmail,
  name: z.string().nullable(),
  role: ZRole,
  claimed: z.boolean(),
  createdAt: z.number(),
});

export type TSlot = z.infer<typeof ZSlot>;

export const ZSlotListResponse = z.object({ slots: z.array(ZSlot) });

export type TSlotListResponse = z.infer<typeof ZSlotListResponse>;

/** Body of `POST /api/v1/admin/slots`. */
export const ZSlotCreate = z.object({
  email: ZEmail,
  name: z.string().min(1).max(128).optional(),
});

export type TSlotCreate = z.infer<typeof ZSlotCreate>;

export const ZOkResponse = z.object({ ok: z.literal(true) });

/** A core-function failure: the ready-to-send envelope, status derived from its code. */
export type TSlotFailure = { readonly ok: false; readonly error: TErrorEnvelope };

export type TSlotCreateResult = { readonly ok: true; readonly user: TUser } | TSlotFailure;

export type TSlotDeleteResult = { readonly ok: true } | TSlotFailure;

export type TSlotResetResult = { readonly ok: true; readonly user: TUser } | TSlotFailure;

const now = (): number => Date.now();

/** Every slot, oldest first — the admin UI lists them in creation order. */
export async function listSlots(db: TDb): Promise<readonly TSlot[]> {
  const rows = await db
    .select({
      id: users.id,
      email: users.email,
      name: users.name,
      role: users.role,
      googleSub: users.googleSub,
      createdAt: users.createdAt,
    })
    .from(users)
    .orderBy(asc(users.createdAt));

  return rows.map((row) => ({
    id: row.id,
    email: row.email,
    name: row.name,
    role: row.role,
    claimed: row.googleSub !== null,
    createdAt: row.createdAt,
  }));
}

/**
 * Creates an unclaimed slot. The email is the identity, so a duplicate is a
 * `CONFLICT` rather than an overwrite of the existing row (plans/05-server-api.md).
 */
export async function createSlot(
  db: TDb,
  input: TSlotCreate,
  actor: TUser,
  context: TAdminAuditContext = {},
): Promise<TSlotCreateResult> {
  const [existing] = await db
    .select({ id: users.id })
    .from(users)
    .where(eq(users.email, input.email))
    .limit(1);

  if (existing !== undefined) {
    return {
      ok: false,
      error: errorResponse("CONFLICT", "email already exists", { reason: "email_exists" }),
    };
  }

  const at = now();
  const user: TUser = {
    id: crypto.randomUUID(),
    email: input.email,
    name: input.name ?? null,
    role: "user",
    createdAt: at,
    updatedAt: at,
  };

  await db.insert(users).values({ ...user, googleSub: null });

  await recordAdminEvent(db, actor.id, "slot.created", { email: user.email }, context);

  return { ok: true, user };
}

/**
 * Deletes a slot and its app-layer cascade: sessions, scopes and scope_apps
 * (plans/02-data-model.md). Audit rows are kept.
 */
export async function deleteSlot(
  db: TDb,
  userId: string,
  actor: TUser,
  context: TAdminAuditContext = {},
): Promise<TSlotDeleteResult> {
  const [target] = await db.select().from(users).where(eq(users.id, userId)).limit(1);

  if (target === undefined) {
    return { ok: false, error: errorResponse("NOT_FOUND", "user not found") };
  }

  if (target.role === "owner") {
    return { ok: false, error: errorResponse("FORBIDDEN", "owner is immutable") };
  }

  const owned = await db.select({ id: scopes.id }).from(scopes).where(eq(scopes.userId, userId));

  if (owned.length > 0) {
    await db.delete(scopeApps).where(
      inArray(
        scopeApps.scopeId,
        owned.map((row) => row.id),
      ),
    );
  }

  await db.delete(scopes).where(eq(scopes.userId, userId));
  await revokeUser(db, userId);
  await db.delete(users).where(eq(users.id, userId));

  await recordAdminEvent(db, actor.id, "slot.deleted", { email: target.email }, context);

  return { ok: true };
}

/**
 * Unbinds the Google `sub` so the next login rebinds it, and revokes every
 * session of the slot (plans/04-auth.md).
 */
export async function resetSlot(
  db: TDb,
  userId: string,
  actor: TUser,
  context: TAdminAuditContext = {},
): Promise<TSlotResetResult> {
  const [target] = await db.select().from(users).where(eq(users.id, userId)).limit(1);

  if (target === undefined) {
    return { ok: false, error: errorResponse("NOT_FOUND", "user not found") };
  }

  if (target.role === "owner") {
    return { ok: false, error: errorResponse("FORBIDDEN", "owner is immutable") };
  }

  const at = now();
  await db.update(users).set({ googleSub: null, updatedAt: at }).where(eq(users.id, userId));
  await revokeUser(db, userId);

  await recordAdminEvent(db, actor.id, "slot.reset", { email: target.email }, context);

  return {
    ok: true,
    user: {
      id: target.id,
      email: target.email,
      name: target.name,
      role: target.role,
      createdAt: target.createdAt,
      updatedAt: at,
    },
  };
}

/** zod issues -> the shared v1 `VALIDATION` envelope (plans/01-standards.md). */
function invalidBody(error: z.ZodError): TErrorEnvelope {
  return validationError(
    error.issues.map((issue) => ({ path: issue.path.join("."), message: issue.message })),
  );
}

export const adminSlotsRoutes = new Hono<HonoAppEnv>();

/**
 * Per-route middleware, not `.use("*")`: these routers mount at `/` and a
 * wildcard middleware would leak into every sibling router's requests.
 */
const guard = [authMiddleware(), requireAdmin()] as const;

adminSlotsRoutes.get("/api/v1/admin/slots", ...guard, async (c) => {
  const slots = await listSlots(getClient(c.env.DB));
  return c.json(ZSlotListResponse.parse({ slots }));
});

adminSlotsRoutes.post("/api/v1/admin/slots", ...guard, async (c) => {
  const parsed = ZSlotCreate.safeParse(await c.req.json().catch(() => undefined));
  if (!parsed.success) {
    return c.json(invalidBody(parsed.error), ERROR_STATUS.VALIDATION);
  }

  const result = await createSlot(getClient(c.env.DB), parsed.data, c.get("user"), auditContext(c));
  if (!result.ok) {
    return c.json(result.error, ERROR_STATUS[result.error.error.code]);
  }

  return c.json(ZUser.parse(result.user), 201);
});

adminSlotsRoutes.delete("/api/v1/admin/slots/:userId", ...guard, async (c) => {
  const result = await deleteSlot(
    getClient(c.env.DB),
    c.req.param("userId"),
    c.get("user"),
    auditContext(c),
  );
  if (!result.ok) {
    return c.json(result.error, ERROR_STATUS[result.error.error.code]);
  }

  return c.json(ZOkResponse.parse({ ok: true }));
});

adminSlotsRoutes.post("/api/v1/admin/slots/:userId/reset", ...guard, async (c) => {
  const result = await resetSlot(
    getClient(c.env.DB),
    c.req.param("userId"),
    c.get("user"),
    auditContext(c),
  );
  if (!result.ok) {
    return c.json(result.error, ERROR_STATUS[result.error.error.code]);
  }

  return c.json(ZUser.parse(result.user));
});
