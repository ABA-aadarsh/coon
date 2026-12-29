import { and, asc, count, eq, gt, inArray, or } from "drizzle-orm";
import { type Context, Hono } from "hono";
import { getCookie } from "hono/cookie";
import { z } from "zod";
import { getClient, type TDb } from "../db/client";
import { chatRoomMembers, chatRooms, sessions, users } from "../db/schema";
import type { TWorkerEnv } from "../env";
import { writeAudit } from "../lib/audit";
import {
  CHAT_DEFAULT_TTL_SECONDS,
  CHAT_MAX_MEMBERS,
  CHAT_MAX_TTL_SECONDS,
  CHAT_MIN_TTL_SECONDS,
  type TChatClosedReason,
  type TChatRoomRole,
  ZChatRoomRole,
} from "../lib/chat-protocol";
import { countRoomMembers, purgeRoom } from "../lib/chat-rooms";
import { hashToken } from "../lib/crypto";
import { ERROR_STATUS, errorResponse, type TErrorEnvelope, validationError } from "../lib/errors";
import { checkRate, type TRateDecision } from "../lib/rate";
import { authMiddleware, type HonoAppEnv } from "../middleware/auth";
import { type TUser, ZEmail, ZGithubLogin, ZId } from "../types";

/**
 * Ephemeral credential chat HTTP API (plans/sprint-2/04-implementation-contract.md).
 *
 * D1 holds only control metadata (rooms + roster). No message, ciphertext,
 * public key or private key is accepted or returned by any HTTP endpoint; keys
 * travel only over the WebSocket to the room's Durable Object.
 */

const SESSION_COOKIE = "coon_session";

const BEARER_PATTERN = /^Bearer\s+(\S+)$/i;

const CHAT_CREATE_WINDOW_MS = 3_600_000;

const CHAT_CREATE_MAX = 10;

const CHAT_ADD_WINDOW_MS = 3_600_000;

const CHAT_ADD_MAX = 60;

export const ZChatRoomCreate = z.object({
  ttlSeconds: z
    .number()
    .int()
    .min(CHAT_MIN_TTL_SECONDS)
    .max(CHAT_MAX_TTL_SECONDS)
    .default(CHAT_DEFAULT_TTL_SECONDS),
});

export type TChatRoomCreate = z.infer<typeof ZChatRoomCreate>;

export const ZChatRoomExtend = z.object({
  ttlSeconds: z.number().int().min(CHAT_MIN_TTL_SECONDS).max(CHAT_MAX_TTL_SECONDS),
});

export type TChatRoomExtend = z.infer<typeof ZChatRoomExtend>;

export const ZChatMemberAdd = z.object({ user: z.string().min(1) });

export type TChatMemberAdd = z.infer<typeof ZChatMemberAdd>;

export const ZChatMember = z.object({
  userId: ZId,
  email: ZEmail.nullable(),
  githubLogin: ZGithubLogin.nullable(),
  name: z.string().nullable(),
  addedAt: z.number(),
});

export type TChatMember = z.infer<typeof ZChatMember>;

export const ZChatRoom = z.object({
  id: ZId,
  creatorId: ZId,
  status: z.literal("active"),
  createdAt: z.number(),
  expiresAt: z.number(),
  members: z.array(ZChatMember),
});

export type TChatRoom = z.infer<typeof ZChatRoom>;

export const ZChatRoomSummary = z.object({
  id: ZId,
  creatorId: ZId,
  role: ZChatRoomRole,
  createdAt: z.number(),
  expiresAt: z.number(),
  memberCount: z.number(),
});

export type TChatRoomSummary = z.infer<typeof ZChatRoomSummary>;

export const ZChatRoomListResponse = z.object({ rooms: z.array(ZChatRoomSummary) });

export type TChatRoomListResponse = z.infer<typeof ZChatRoomListResponse>;

export const ZChatMemberListResponse = z.object({ members: z.array(ZChatMember) });

export type TChatMemberListResponse = z.infer<typeof ZChatMemberListResponse>;

export const ZChatMemberAddResponse = z.object({ member: ZChatMember });

export type TChatMemberAddResponse = z.infer<typeof ZChatMemberAddResponse>;

export const ZChatOkResponse = z.object({ ok: z.literal(true) });

export type TChatOkResponse = z.infer<typeof ZChatOkResponse>;

/** Best-effort request metadata for audit rows (`ip` header, UA). */
export type TChatRequestMeta = {
  readonly ip?: string;
  readonly userAgent?: string;
};

/** A core-function failure: ready-to-send envelope, status derived from its code. */
export type TChatFailure = { readonly ok: false; readonly error: TErrorEnvelope };

export type TChatRoomCreateResult = { readonly ok: true; readonly room: TChatRoom } | TChatFailure;

export type TChatMemberAddResult =
  | { readonly ok: true; readonly member: TChatMember }
  | TChatFailure;

export type TChatMemberRemoveResult = { readonly ok: true } | TChatFailure;

export type TChatRoomExtendResult = { readonly ok: true; readonly room: TChatRoom } | TChatFailure;

export type TChatRoomCloseResult = { readonly ok: true } | TChatFailure;

type TChatRoomRow = {
  readonly id: string;
  readonly creatorId: string;
  readonly status: "active" | "closing";
  readonly createdAt: number;
  readonly expiresAt: number;
};

const now = (): number => Date.now();

/** Name shown in presence frames: account name, then GitHub login, then email. */
export function chatDisplayName(user: {
  readonly name: string | null;
  readonly githubLogin: string | null;
  readonly email: string | null;
}): string {
  return user.name ?? user.githubLogin ?? user.email ?? "";
}

async function findActiveRoom(
  db: TDb,
  roomId: string,
  at: number,
): Promise<TChatRoomRow | undefined> {
  const [row] = await db
    .select()
    .from(chatRooms)
    .where(
      and(eq(chatRooms.id, roomId), eq(chatRooms.status, "active"), gt(chatRooms.expiresAt, at)),
    )
    .limit(1);
  return row;
}

async function hasMember(db: TDb, roomId: string, userId: string): Promise<boolean> {
  const [row] = await db
    .select({ userId: chatRoomMembers.userId })
    .from(chatRoomMembers)
    .where(and(eq(chatRoomMembers.roomId, roomId), eq(chatRoomMembers.userId, userId)))
    .limit(1);
  return row !== undefined;
}

async function loadRoomMembers(db: TDb, roomId: string): Promise<TChatMember[]> {
  const rows = await db
    .select({
      userId: chatRoomMembers.userId,
      addedAt: chatRoomMembers.addedAt,
      email: users.email,
      githubLogin: users.githubLogin,
      name: users.name,
    })
    .from(chatRoomMembers)
    .leftJoin(users, eq(chatRoomMembers.userId, users.id))
    .where(eq(chatRoomMembers.roomId, roomId))
    .orderBy(asc(chatRoomMembers.addedAt), asc(chatRoomMembers.userId));

  return rows.map((row) =>
    ZChatMember.parse({
      userId: row.userId,
      email: row.email,
      githubLogin: row.githubLogin,
      name: row.name,
      addedAt: row.addedAt,
    }),
  );
}

/** Internal Worker -> Durable Object call; no client headers or token pass through. */
async function callChatRoom(
  env: TWorkerEnv,
  roomId: string,
  path: string,
  body: unknown,
): Promise<Response> {
  const stub = env.CHAT_ROOM.get(env.CHAT_ROOM.idFromName(roomId));
  const request = new Request(`https://chat-room.internal${path}`, {
    method: "POST",
    headers: { "content-type": "application/json" },
    body: JSON.stringify(body),
  });
  return await stub.fetch(request);
}

async function notifyChatRoom(
  env: TWorkerEnv,
  roomId: string,
  path: string,
  body: unknown,
  failureEvent: string,
): Promise<void> {
  try {
    const response = await callChatRoom(env, roomId, path, body);
    if (!response.ok) {
      console.log(JSON.stringify({ event: failureEvent }));
    }
  } catch {
    // The DO cache refreshes from D1 within 5 seconds; D1 is authoritative.
    console.log(JSON.stringify({ event: failureEvent }));
  }
}

/** Creates a room row + creator membership row, arms the expiry alarm, audits. */
export async function createChatRoom(
  env: TWorkerEnv,
  db: TDb,
  input: TChatRoomCreate,
  actor: TUser,
  at: number = now(),
  context: TChatRequestMeta = {},
): Promise<TChatRoomCreateResult> {
  const id = crypto.randomUUID();
  const expiresAt = at + input.ttlSeconds * 1000;

  await db.batch([
    db.insert(chatRooms).values({
      id,
      creatorId: actor.id,
      status: "active",
      createdAt: at,
      expiresAt,
    }),
    db.insert(chatRoomMembers).values({
      roomId: id,
      userId: actor.id,
      addedBy: actor.id,
      addedAt: at,
    }),
  ]);

  try {
    const response = await callChatRoom(env, id, "/internal/arm", { expiresAt });
    if (!response.ok) {
      throw new Error("arm failed");
    }
  } catch {
    // Roll back both rows so no unarmed active room lingers.
    await purgeRoom(db, id);
    return { ok: false, error: errorResponse("SERVER_ERROR", "failed to create room") };
  }

  // Every room creation is audited; meta is metadata only, never content.
  const meta = { roomId: id, ttlSeconds: input.ttlSeconds };
  const audit: {
    actorId: string;
    action: "chat.room_created";
    meta: { roomId: string; ttlSeconds: number };
    ip?: string;
    userAgent?: string;
  } = { actorId: actor.id, action: "chat.room_created", meta };
  if (context.ip !== undefined) {
    audit.ip = context.ip;
  }
  if (context.userAgent !== undefined) {
    audit.userAgent = context.userAgent;
  }
  await writeAudit(db, audit);

  const room = ZChatRoom.parse({
    id,
    creatorId: actor.id,
    status: "active",
    createdAt: at,
    expiresAt,
    members: [
      {
        userId: actor.id,
        email: actor.email,
        githubLogin: actor.githubLogin,
        name: actor.name,
        addedAt: at,
      },
    ],
  });

  return { ok: true, room };
}

/** Active rooms where the caller is a member. */
export async function listChatRooms(
  db: TDb,
  userId: string,
  at: number = now(),
): Promise<readonly TChatRoomSummary[]> {
  const rows = await db
    .select({
      id: chatRooms.id,
      creatorId: chatRooms.creatorId,
      createdAt: chatRooms.createdAt,
      expiresAt: chatRooms.expiresAt,
    })
    .from(chatRooms)
    .innerJoin(chatRoomMembers, eq(chatRoomMembers.roomId, chatRooms.id))
    .where(
      and(
        eq(chatRoomMembers.userId, userId),
        eq(chatRooms.status, "active"),
        gt(chatRooms.expiresAt, at),
      ),
    )
    .orderBy(asc(chatRooms.createdAt), asc(chatRooms.id));

  const ids = rows.map((row) => row.id);
  const counts =
    ids.length === 0
      ? []
      : await db
          .select({ roomId: chatRoomMembers.roomId, n: count() })
          .from(chatRoomMembers)
          .where(inArray(chatRoomMembers.roomId, ids))
          .groupBy(chatRoomMembers.roomId);
  const countByRoom = new Map(counts.map((row) => [row.roomId, row.n]));

  return rows.map((row) => {
    const role: TChatRoomRole = row.creatorId === userId ? "creator" : "member";
    return ZChatRoomSummary.parse({
      id: row.id,
      creatorId: row.creatorId,
      role,
      createdAt: row.createdAt,
      expiresAt: row.expiresAt,
      memberCount: countByRoom.get(row.id) ?? 0,
    });
  });
}

/** Members of an active room for a current member; null -> 404 NOT_FOUND. */
export async function getChatRoomMembers(
  db: TDb,
  roomId: string,
  callerId: string,
  at: number = now(),
): Promise<readonly TChatMember[] | null> {
  const room = await findActiveRoom(db, roomId, at);
  if (room === undefined) {
    return null;
  }
  if (!(await hasMember(db, roomId, callerId))) {
    return null;
  }
  return await loadRoomMembers(db, roomId);
}

/** Creator adds a member by exact email or GitHub login (case-insensitive). */
export async function addChatRoomMember(
  env: TWorkerEnv,
  db: TDb,
  roomId: string,
  input: TChatMemberAdd,
  actor: TUser,
  at: number = now(),
): Promise<TChatMemberAddResult> {
  const room = await findActiveRoom(db, roomId, at);
  if (room === undefined) {
    return { ok: false, error: errorResponse("NOT_FOUND", "not found") };
  }
  if (room.creatorId !== actor.id) {
    return { ok: false, error: errorResponse("FORBIDDEN", "creator only") };
  }

  const identity = input.user.toLowerCase();
  const [target] = await db
    .select({
      id: users.id,
      email: users.email,
      githubLogin: users.githubLogin,
      name: users.name,
    })
    .from(users)
    .where(or(eq(users.email, identity), eq(users.githubLogin, identity)))
    .limit(1);
  if (target === undefined) {
    return { ok: false, error: errorResponse("NOT_FOUND", "user not found") };
  }

  if (await hasMember(db, roomId, target.id)) {
    return {
      ok: false,
      error: errorResponse("CONFLICT", "already a member", { reason: "already_member" }),
    };
  }

  const memberCount = await countRoomMembers(db, roomId);
  if (memberCount >= CHAT_MAX_MEMBERS) {
    return {
      ok: false,
      error: errorResponse("CONFLICT", "room is full", { reason: "room_full" }),
    };
  }

  await db.insert(chatRoomMembers).values({
    roomId,
    userId: target.id,
    addedBy: actor.id,
    addedAt: at,
  });

  // Invalidate the DO recipient cache so the new member is usable immediately;
  // a failed notification still refreshes from D1 within 5 seconds.
  await notifyChatRoom(env, roomId, "/internal/invalidate", {}, "chat_invalidate_failed");

  const member = ZChatMember.parse({
    userId: target.id,
    email: target.email,
    githubLogin: target.githubLogin,
    name: target.name,
    addedAt: at,
  });
  return { ok: true, member };
}

/** Creator removes a non-creator member and asks the DO to close their sockets. */
export async function removeChatRoomMember(
  env: TWorkerEnv,
  db: TDb,
  roomId: string,
  targetUserId: string,
  actor: TUser,
  at: number = now(),
): Promise<TChatMemberRemoveResult> {
  const room = await findActiveRoom(db, roomId, at);
  if (room === undefined) {
    return { ok: false, error: errorResponse("NOT_FOUND", "not found") };
  }
  if (room.creatorId !== actor.id) {
    return { ok: false, error: errorResponse("FORBIDDEN", "creator only") };
  }
  if (targetUserId === room.creatorId) {
    return {
      ok: false,
      error: errorResponse("VALIDATION", "creator cannot be removed", {
        reason: "creator_cannot_be_removed",
      }),
    };
  }
  if (!(await hasMember(db, roomId, targetUserId))) {
    return { ok: false, error: errorResponse("NOT_FOUND", "not found") };
  }

  await db
    .delete(chatRoomMembers)
    .where(and(eq(chatRoomMembers.roomId, roomId), eq(chatRoomMembers.userId, targetUserId)));

  await notifyChatRoom(
    env,
    roomId,
    "/internal/close-user",
    { userId: targetUserId },
    "chat_close_user_failed",
  );

  return { ok: true };
}

/** Extends the absolute lifetime from creation; no shortening, max 3600s. */
export async function extendChatRoom(
  env: TWorkerEnv,
  db: TDb,
  roomId: string,
  input: TChatRoomExtend,
  actor: TUser,
  at: number = now(),
): Promise<TChatRoomExtendResult> {
  const room = await findActiveRoom(db, roomId, at);
  if (room === undefined) {
    return { ok: false, error: errorResponse("NOT_FOUND", "not found") };
  }
  if (room.creatorId !== actor.id) {
    return { ok: false, error: errorResponse("FORBIDDEN", "creator only") };
  }

  const currentLifetimeSeconds = (room.expiresAt - room.createdAt) / 1000;
  if (input.ttlSeconds <= currentLifetimeSeconds) {
    return {
      ok: false,
      error: validationError([
        { path: "ttlSeconds", message: "must be greater than the current lifetime" },
      ]),
    };
  }

  const expiresAt = room.createdAt + input.ttlSeconds * 1000;
  await db
    .update(chatRooms)
    .set({ expiresAt })
    .where(and(eq(chatRooms.id, roomId), eq(chatRooms.status, "active")));

  try {
    const response = await callChatRoom(env, roomId, "/internal/extend", { expiresAt });
    if (!response.ok) {
      throw new Error("extend failed");
    }
  } catch {
    // Revert D1 so the Worker's expiry view matches the un-extended alarm and
    // attachments instead of hiding the room early.
    await db.update(chatRooms).set({ expiresAt: room.expiresAt }).where(eq(chatRooms.id, roomId));
    return { ok: false, error: errorResponse("SERVER_ERROR", "failed to extend room") };
  }

  const members = await loadRoomMembers(db, roomId);
  const updated = ZChatRoom.parse({
    id: room.id,
    creatorId: room.creatorId,
    status: "active",
    createdAt: room.createdAt,
    expiresAt,
    members,
  });
  return { ok: true, room: updated };
}

/**
 * Creator, admin or owner closes a room. The row moves to `closing` first; the
 * Durable Object purges D1 + storage and only then does the call succeed.
 * Admin/owner force-close of another user's room writes one audit row.
 */
export async function closeChatRoom(
  env: TWorkerEnv,
  db: TDb,
  roomId: string,
  actor: TUser,
  context: TChatRequestMeta = {},
): Promise<TChatRoomCloseResult> {
  const [room] = await db.select().from(chatRooms).where(eq(chatRooms.id, roomId)).limit(1);
  if (room === undefined) {
    return { ok: false, error: errorResponse("NOT_FOUND", "not found") };
  }

  const isCreator = actor.id === room.creatorId;
  const isPrivileged = actor.role === "admin" || actor.role === "owner";
  if (!isCreator && !isPrivileged) {
    return { ok: false, error: errorResponse("FORBIDDEN", "not permitted") };
  }

  await db
    .update(chatRooms)
    .set({ status: "closing" })
    .where(and(eq(chatRooms.id, roomId), eq(chatRooms.status, "active")));

  const reason: TChatClosedReason = "closed";
  try {
    const response = await callChatRoom(env, roomId, "/internal/close", { reason });
    if (!response.ok) {
      throw new Error("close failed");
    }
  } catch {
    // Row stays `closing`: hidden and blocked; caller may retry or cron sweeps.
    return { ok: false, error: errorResponse("SERVER_ERROR", "failed to close room") };
  }

  // Creator-initiated close is not audited; only admin/owner force-close is.
  if (!isCreator && isPrivileged) {
    const audit: {
      actorId: string;
      action: "chat.room_closed";
      meta: { roomId: string; reason: "admin" | "owner" };
      ip?: string;
      userAgent?: string;
    } = {
      actorId: actor.id,
      action: "chat.room_closed",
      meta: { roomId, reason: actor.role === "owner" ? "owner" : "admin" },
    };
    if (context.ip !== undefined) {
      audit.ip = context.ip;
    }
    if (context.userAgent !== undefined) {
      audit.userAgent = context.userAgent;
    }
    await writeAudit(db, audit);
  }

  return { ok: true };
}

/** zod issues -> the shared v1 VALIDATION envelope (plans/01-standards.md). */
function invalidBody(error: z.ZodError): TErrorEnvelope {
  return validationError(
    error.issues.map((issue) => ({ path: issue.path.join("."), message: issue.message })),
  );
}

/** Optional audit columns, omitted entirely when the header is absent. */
function requestMeta(c: Context<HonoAppEnv>): TChatRequestMeta {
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

async function checkChatRate(
  db: TDb,
  bucket: string,
  at: number,
  windowMs: number,
  max: number,
): Promise<TRateDecision> {
  const decision = await checkRate(db, bucket, at, windowMs, max);
  if (!decision.allowed) {
    console.log(JSON.stringify({ event: "rate_limited" }));
  }
  return decision;
}

function rateLimitedResponse(c: Context<HonoAppEnv>, decision: TRateDecision): Response {
  return c.json(
    errorResponse("RATE_LIMITED", "too many requests", {
      retryAfterSeconds: decision.retryAfterSeconds ?? 0,
    }),
    ERROR_STATUS.RATE_LIMITED,
  );
}

/** The session token presented by the request; cookie wins over bearer. */
function presentedSessionToken(c: Context<HonoAppEnv>): {
  readonly token: string | null;
  readonly cookie: boolean;
} {
  const cookie = getCookie(c, SESSION_COOKIE);
  if (cookie !== undefined && cookie !== "") {
    return { token: cookie, cookie: true };
  }
  const header = c.req.header("Authorization");
  if (header === undefined) {
    return { token: null, cookie: false };
  }
  const match = BEARER_PATTERN.exec(header.trim());
  return { token: match?.[1] ?? null, cookie: false };
}

export const chatRoutes = new Hono<HonoAppEnv>();

/**
 * Per-route middleware, not `.use("*")`: these routers mount at `/` and a
 * wildcard middleware would leak into every sibling router's requests.
 */
const guard = [authMiddleware()] as const;

chatRoutes.post("/api/v1/chat/rooms", ...guard, async (c) => {
  const parsed = ZChatRoomCreate.safeParse(await c.req.json().catch(() => undefined));
  if (!parsed.success) {
    return c.json(invalidBody(parsed.error), ERROR_STATUS.VALIDATION);
  }

  const db = getClient(c.env.DB);
  const user = c.get("user");
  const at = Date.now();
  const decision = await checkChatRate(
    db,
    `chat.create:${user.id}`,
    at,
    CHAT_CREATE_WINDOW_MS,
    CHAT_CREATE_MAX,
  );
  if (!decision.allowed) {
    return rateLimitedResponse(c, decision);
  }

  const result = await createChatRoom(c.env, db, parsed.data, user, at, requestMeta(c));
  if (!result.ok) {
    return c.json(result.error, ERROR_STATUS[result.error.error.code]);
  }
  return c.json(ZChatRoom.parse(result.room), 201);
});

chatRoutes.get("/api/v1/chat/rooms", ...guard, async (c) => {
  const rooms = await listChatRooms(getClient(c.env.DB), c.get("user").id);
  return c.json(ZChatRoomListResponse.parse({ rooms }));
});

chatRoutes.get("/api/v1/chat/rooms/:roomId/members", ...guard, async (c) => {
  const members = await getChatRoomMembers(
    getClient(c.env.DB),
    c.req.param("roomId"),
    c.get("user").id,
  );
  if (members === null) {
    return c.json(errorResponse("NOT_FOUND", "not found"), ERROR_STATUS.NOT_FOUND);
  }
  return c.json(ZChatMemberListResponse.parse({ members }));
});

chatRoutes.post("/api/v1/chat/rooms/:roomId/members", ...guard, async (c) => {
  const parsed = ZChatMemberAdd.safeParse(await c.req.json().catch(() => undefined));
  if (!parsed.success) {
    return c.json(invalidBody(parsed.error), ERROR_STATUS.VALIDATION);
  }

  const db = getClient(c.env.DB);
  const user = c.get("user");
  const decision = await checkChatRate(
    db,
    `chat.add:${user.id}`,
    Date.now(),
    CHAT_ADD_WINDOW_MS,
    CHAT_ADD_MAX,
  );
  if (!decision.allowed) {
    return rateLimitedResponse(c, decision);
  }

  const result = await addChatRoomMember(c.env, db, c.req.param("roomId"), parsed.data, user);
  if (!result.ok) {
    return c.json(result.error, ERROR_STATUS[result.error.error.code]);
  }
  return c.json(ZChatMemberAddResponse.parse({ member: result.member }), 201);
});

chatRoutes.delete("/api/v1/chat/rooms/:roomId/members/:userId", ...guard, async (c) => {
  const result = await removeChatRoomMember(
    c.env,
    getClient(c.env.DB),
    c.req.param("roomId"),
    c.req.param("userId"),
    c.get("user"),
  );
  if (!result.ok) {
    return c.json(result.error, ERROR_STATUS[result.error.error.code]);
  }
  return c.json(ZChatOkResponse.parse({ ok: true }));
});

chatRoutes.post("/api/v1/chat/rooms/:roomId/extend", ...guard, async (c) => {
  const parsed = ZChatRoomExtend.safeParse(await c.req.json().catch(() => undefined));
  if (!parsed.success) {
    return c.json(invalidBody(parsed.error), ERROR_STATUS.VALIDATION);
  }

  const result = await extendChatRoom(
    c.env,
    getClient(c.env.DB),
    c.req.param("roomId"),
    parsed.data,
    c.get("user"),
  );
  if (!result.ok) {
    return c.json(result.error, ERROR_STATUS[result.error.error.code]);
  }
  return c.json(ZChatRoom.parse(result.room));
});

chatRoutes.post("/api/v1/chat/rooms/:roomId/close", ...guard, async (c) => {
  const result = await closeChatRoom(
    c.env,
    getClient(c.env.DB),
    c.req.param("roomId"),
    c.get("user"),
    requestMeta(c),
  );
  if (!result.ok) {
    return c.json(result.error, ERROR_STATUS[result.error.error.code]);
  }
  return c.json(ZChatOkResponse.parse({ ok: true }));
});

chatRoutes.get("/api/v1/chat/rooms/:roomId/ws", ...guard, async (c) => {
  const user = c.get("user");
  const presented = presentedSessionToken(c);
  const origin = c.req.header("Origin");
  const expectedOrigin = new URL(c.req.url).origin;

  // Cross-site WebSocket hijacking defense (design section 7.2): a cookie is
  // acceptable only with an exact Origin match; a bearer request has no Origin
  // requirement but a present Origin must still match.
  if (presented.cookie && (origin === undefined || origin !== expectedOrigin)) {
    return c.json(errorResponse("FORBIDDEN", "origin not allowed"), ERROR_STATUS.FORBIDDEN);
  }
  if (!presented.cookie && origin !== undefined && origin !== expectedOrigin) {
    return c.json(errorResponse("FORBIDDEN", "origin not allowed"), ERROR_STATUS.FORBIDDEN);
  }

  const upgrade = c.req.header("Upgrade");
  if (upgrade === undefined || upgrade.toLowerCase() !== "websocket") {
    return c.json(errorResponse("VALIDATION", "websocket upgrade required"), 426);
  }

  const db = getClient(c.env.DB);
  const roomId = c.req.param("roomId");
  const at = Date.now();
  const room = await findActiveRoom(db, roomId, at);
  if (room === undefined || !(await hasMember(db, roomId, user.id))) {
    return c.json(errorResponse("NOT_FOUND", "not found"), ERROR_STATUS.NOT_FOUND);
  }

  if (presented.token === null) {
    return c.json(errorResponse("UNAUTHORIZED", "missing session"), ERROR_STATUS.UNAUTHORIZED);
  }
  const [sessionRow] = await db
    .select({ expiresAt: sessions.expiresAt })
    .from(sessions)
    .where(eq(sessions.tokenHash, await hashToken(presented.token)))
    .limit(1);
  if (sessionRow === undefined) {
    return c.json(errorResponse("UNAUTHORIZED", "invalid session"), ERROR_STATUS.UNAUTHORIZED);
  }

  // Fresh internal request: no client headers (including spoofed identity
  // headers) and never the session token are forwarded to the DO.
  const roomRole: TChatRoomRole = user.id === room.creatorId ? "creator" : "member";
  const headers = new Headers();
  headers.set("Upgrade", "websocket");
  headers.set("Connection", "Upgrade");
  headers.set("X-Coon-Room-Id", room.id);
  headers.set("X-Coon-User-Id", user.id);
  headers.set("X-Coon-User-Name", encodeURIComponent(chatDisplayName(user)));
  headers.set("X-Coon-User-Role", roomRole);
  headers.set("X-Coon-Session-Expires-At", String(sessionRow.expiresAt));
  headers.set("X-Coon-Room-Expires-At", String(room.expiresAt));

  const stub = c.env.CHAT_ROOM.get(c.env.CHAT_ROOM.idFromName(room.id));
  try {
    const response = await stub.fetch(
      new Request("https://chat-room.internal/ws", { method: "GET", headers }),
    );
    if (response.status === 101) {
      return response;
    }
    console.log(JSON.stringify({ event: "chat_ws_upgrade_failed", status: response.status }));
  } catch {
    console.log(JSON.stringify({ event: "chat_ws_upgrade_failed", status: 0 }));
  }
  return c.json(errorResponse("SERVER_ERROR", "upgrade failed"), ERROR_STATUS.SERVER_ERROR);
});
