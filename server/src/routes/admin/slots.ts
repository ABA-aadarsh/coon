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
import { type TUser, ZEmail, ZGithubLogin, ZId, ZRole, ZUser } from "../../types";
import { auditContext, recordAdminEvent, type TAdminAuditContext } from "./audit";

/**
 * Slots — users created ahead of their first login (plans/04-auth.md).
 * `github_id = NULL` marks an unclaimed slot; the first successful OAuth login
 * binds it. A slot is identified by an email, a GitHub login, or both. Owner
 * rows are immutable: no delete, no reset.
 *
 * Every write emits exactly one audit row (plans/06-audit.md) and the router
 * handlers below are thin mappers over the exported core functions, so the
 * phase-4 owner UI reuses them with form input instead of JSON.
 */

/** One row of `GET /api/v1/admin/slots`; `claimed` = `github_id !== null`. */
export const ZSlot = z.object({
  id: ZId,
  email: ZEmail.nullable(),
  githubLogin: ZGithubLogin.nullable(),
  name: z.string().nullable(),
  role: ZRole,
  claimed: z.boolean(),
  createdAt: z.number(),
});

export type TSlot = z.infer<typeof ZSlot>;

export const ZSlotListResponse = z.object({ slots: z.array(ZSlot) });

export type TSlotListResponse = z.infer<typeof ZSlotListResponse>;

/** Empty form fields arrive as "" and mean "not provided". */
const ZOptionalEmail = z.preprocess(
  (value) => (value === "" ? undefined : value),
  ZEmail.optional(),
);

const ZOptionalLogin = z.preprocess(
  (value) => (value === "" ? undefined : value),
  ZGithubLogin.optional(),
);

/** Body of `POST /api/v1/admin/slots`: an email, a GitHub login, or both. */
export const ZSlotCreate = z
  .object({
    email: ZOptionalEmail,
    githubLogin: ZOptionalLogin,
    name: z.string().min(1).max(128).optional(),
  })
  .refine((input) => input.email !== undefined || input.githubLogin !== undefined, {
    message: "an email or a github login is required",
    path: ["email"],
  });

export type TSlotCreate = z.infer<typeof ZSlotCreate>;

export const ZOkResponse = z.object({ ok: z.literal(true) });

/** A core-function failure: the ready-to-send envelope, status derived from its code. */
export type TSlotFailure = { readonly ok: false; readonly error: TErrorEnvelope };

export type TSlotCreateResult = { readonly ok: true; readonly slot: TSlot } | TSlotFailure;

export type TSlotDeleteResult = { readonly ok: true } | TSlotFailure;

export type TSlotResetResult = { readonly ok: true; readonly user: TUser } | TSlotFailure;

const now = (): number => Date.now();

/** Every slot, oldest first — the admin UI lists them in creation order. */
export async function listSlots(db: TDb): Promise<readonly TSlot[]> {
  const rows = await db
    .select({
      id: users.id,
      email: users.email,
      githubLogin: users.githubLogin,
      name: users.name,
      role: users.role,
      githubId: users.githubId,
      createdAt: users.createdAt,
    })
    .from(users)
    .orderBy(asc(users.createdAt));

  return rows.map((row) => ({
    id: row.id,
    email: row.email,
    githubLogin: row.githubLogin,
    name: row.name,
    role: row.role,
    claimed: row.githubId !== null,
    createdAt: row.createdAt,
  }));
}

/**
 * Creates an unclaimed slot from an email, a GitHub login, or both. Either
 * value is an identity, so a duplicate is a `CONFLICT` rather than an overwrite
 * of the existing row (plans/05-server-api.md).
 */
export async function createSlot(
  db: TDb,
  input: TSlotCreate,
  actor: TUser,
  context: TAdminAuditContext = {},
): Promise<TSlotCreateResult> {
  if (input.email !== undefined) {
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
  }

  if (input.githubLogin !== undefined) {
    const [existing] = await db
      .select({ id: users.id })
      .from(users)
      .where(eq(users.githubLogin, input.githubLogin))
      .limit(1);
    if (existing !== undefined) {
      return {
        ok: false,
        error: errorResponse("CONFLICT", "github login already exists", {
          reason: "login_exists",
        }),
      };
    }
  }

  const at = now();
  const slot: TSlot = {
    id: crypto.randomUUID(),
    email: input.email ?? null,
    githubLogin: input.githubLogin ?? null,
    name: input.name ?? null,
    role: "user",
    claimed: false,
    createdAt: at,
  };

  await db.insert(users).values({
    id: slot.id,
    email: slot.email,
    githubLogin: slot.githubLogin,
    githubId: null,
    name: slot.name,
    role: slot.role,
    createdAt: at,
    updatedAt: at,
  });

  await recordAdminEvent(db, actor.id, "slot.created", identityMeta(slot), context);

  return { ok: true, slot };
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

  await recordAdminEvent(db, actor.id, "slot.deleted", identityMeta(target), context);

  return { ok: true };
}

/**
 * Unbinds the GitHub account so the next login rebinds it, and revokes every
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
  await db.update(users).set({ githubId: null, updatedAt: at }).where(eq(users.id, userId));
  await revokeUser(db, userId);

  await recordAdminEvent(db, actor.id, "slot.reset", identityMeta(target), context);

  return {
    ok: true,
    user: {
      id: target.id,
      email: target.email,
      githubLogin: target.githubLogin,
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

/** Audit meta for a slot: whichever identity fields exist, nothing else. */
function identityMeta(slot: {
  readonly email: string | null;
  readonly githubLogin: string | null;
}): Record<string, string> {
  const meta: Record<string, string> = {};
  if (slot.email !== null) {
    meta.email = slot.email;
  }
  if (slot.githubLogin !== null) {
    meta.login = slot.githubLogin;
  }
  return meta;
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

  return c.json(ZSlot.parse(result.slot), 201);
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
