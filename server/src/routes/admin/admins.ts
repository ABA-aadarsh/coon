import { asc, eq, inArray } from "drizzle-orm";
import { Hono } from "hono";
import { z } from "zod";
import { getClient, type TDb } from "../../db/client";
import { users } from "../../db/schema";
import {
  ERROR_STATUS,
  errorResponse,
  type TErrorEnvelope,
  validationError,
} from "../../lib/errors";
import { revokeUser } from "../../lib/sessions";
import { authMiddleware, type HonoAppEnv } from "../../middleware/auth";
import { requireOwner } from "../../middleware/require-role";
import { type TUser, ZId, ZUser } from "../../types";
import { auditContext, recordAdminEvent, type TAdminAuditContext } from "./audit";

/**
 * Admin management — owner only (plans/04-auth.md). Admins are promoted from
 * claimed, existing `user` rows; demotion revokes their sessions and leaves
 * their scopes untouched (they never needed scopes while bypassing them).
 * The owner row is immutable: no demote, and the core function never selects it.
 */

export const ZAdminListResponse = z.object({ admins: z.array(ZUser) });

export type TAdminListResponse = z.infer<typeof ZAdminListResponse>;

/** Body of `POST /api/v1/admin/admins`. */
export const ZAdminCreate = z.object({ userId: ZId });

export type TAdminCreate = z.infer<typeof ZAdminCreate>;

export const ZOkResponse = z.object({ ok: z.literal(true) });

/** A core-function failure: the ready-to-send envelope, status derived from its code. */
export type TAdminFailure = { readonly ok: false; readonly error: TErrorEnvelope };

export type TAdminCreateResult = { readonly ok: true; readonly user: TUser } | TAdminFailure;

export type TAdminDemoteResult = { readonly ok: true } | TAdminFailure;

/** Owner and admins, oldest first (the owner row was created at boot). */
export async function listAdmins(db: TDb): Promise<readonly TUser[]> {
  return await db
    .select({
      id: users.id,
      email: users.email,
      githubLogin: users.githubLogin,
      name: users.name,
      role: users.role,
      createdAt: users.createdAt,
      updatedAt: users.updatedAt,
    })
    .from(users)
    .where(inArray(users.role, ["owner", "admin"]))
    .orderBy(asc(users.createdAt));
}

/**
 * Promotes a claimed `user` row to `admin`. Missing rows, unclaimed slots, the
 * owner and existing admins all answer `422 not_claimable` — the endpoint
 * promotes one thing only, so every other target is the same refusal
 * (plans/05-server-api.md).
 */
export async function createAdmin(
  db: TDb,
  input: TAdminCreate,
  actor: TUser,
  context: TAdminAuditContext = {},
): Promise<TAdminCreateResult> {
  const [target] = await db.select().from(users).where(eq(users.id, input.userId)).limit(1);

  if (target === undefined || target.role !== "user" || target.githubId === null) {
    return {
      ok: false,
      error: errorResponse("VALIDATION", "target user is not claimable", {
        reason: "not_claimable",
      }),
    };
  }

  const at = Date.now();
  await db.update(users).set({ role: "admin", updatedAt: at }).where(eq(users.id, target.id));

  await recordAdminEvent(db, actor.id, "admin.created", targetMeta(target), context);

  return {
    ok: true,
    user: {
      id: target.id,
      email: target.email,
      githubLogin: target.githubLogin,
      name: target.name,
      role: "admin",
      createdAt: target.createdAt,
      updatedAt: at,
    },
  };
}

/**
 * Demotes an admin to `user` and revokes their sessions; scopes stay as-is
 * (plans/02-data-model.md). The owner row is refused. A row that is already a
 * plain user has no admin role to remove, so it answers `404 NOT_FOUND`.
 */
export async function demoteAdmin(
  db: TDb,
  userId: string,
  actor: TUser,
  context: TAdminAuditContext = {},
): Promise<TAdminDemoteResult> {
  const [target] = await db.select().from(users).where(eq(users.id, userId)).limit(1);

  if (target === undefined) {
    return { ok: false, error: errorResponse("NOT_FOUND", "admin not found") };
  }

  if (target.role === "owner") {
    return { ok: false, error: errorResponse("FORBIDDEN", "owner is immutable") };
  }

  if (target.role !== "admin") {
    return { ok: false, error: errorResponse("NOT_FOUND", "admin not found") };
  }

  await db.update(users).set({ role: "user", updatedAt: Date.now() }).where(eq(users.id, userId));
  await revokeUser(db, userId);

  await recordAdminEvent(db, actor.id, "admin.demoted", targetMeta(target), context);

  return { ok: true };
}

/** Audit meta for one promotion/demotion target: only the identity fields present. */
function targetMeta(target: {
  readonly id: string;
  readonly email: string | null;
  readonly githubLogin: string | null;
}): Record<string, string> {
  const meta: Record<string, string> = { targetUserId: target.id };
  if (target.email !== null) {
    meta.targetEmail = target.email;
  }
  if (target.githubLogin !== null) {
    meta.targetLogin = target.githubLogin;
  }
  return meta;
}

/** zod issues -> the shared v1 `VALIDATION` envelope (plans/01-standards.md). */
function invalidBody(error: z.ZodError): TErrorEnvelope {
  return validationError(
    error.issues.map((issue) => ({ path: issue.path.join("."), message: issue.message })),
  );
}

export const adminAdminsRoutes = new Hono<HonoAppEnv>();

// Owner only: admins may not list, create or demote admins (plans/04-auth.md).
/**
 * Per-route middleware, not `.use("*")`: these routers mount at `/` and a
 * wildcard middleware would leak into every sibling router's requests.
 */
const guard = [authMiddleware(), requireOwner()] as const;

adminAdminsRoutes.get("/api/v1/admin/admins", ...guard, async (c) => {
  const admins = await listAdmins(getClient(c.env.DB));
  return c.json(ZAdminListResponse.parse({ admins }));
});

adminAdminsRoutes.post("/api/v1/admin/admins", ...guard, async (c) => {
  const parsed = ZAdminCreate.safeParse(await c.req.json().catch(() => undefined));
  if (!parsed.success) {
    return c.json(invalidBody(parsed.error), ERROR_STATUS.VALIDATION);
  }

  const result = await createAdmin(
    getClient(c.env.DB),
    parsed.data,
    c.get("user"),
    auditContext(c),
  );
  if (!result.ok) {
    return c.json(result.error, ERROR_STATUS[result.error.error.code]);
  }

  return c.json(ZUser.parse(result.user), 201);
});

adminAdminsRoutes.delete("/api/v1/admin/admins/:userId", ...guard, async (c) => {
  const result = await demoteAdmin(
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
