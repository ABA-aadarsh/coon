import { and, asc, count, eq, gt, inArray } from "drizzle-orm";
import { Hono } from "hono";
import { z } from "zod";
import { getClient, type TDb } from "../../db/client";
import { chatRoomMembers, chatRooms, users } from "../../db/schema";
import { ERROR_STATUS, type TErrorEnvelope, validationError } from "../../lib/errors";
import { authMiddleware, type HonoAppEnv } from "../../middleware/auth";
import { requireAdmin } from "../../middleware/require-role";
import { ZId } from "../../types";

/**
 * Admin/owner chat room listing (plans/sprint-2 contract): active rooms with
 * metadata only, paginated. Admins never receive members' keys, content, or
 * any ability to join a room without being added by its creator.
 */

const DEFAULT_LIMIT = 50;

const MAX_LIMIT = 100;

export const ZAdminChatRoom = z.object({
  id: ZId,
  creatorId: ZId,
  creatorEmail: z.string().nullable(),
  createdAt: z.number(),
  expiresAt: z.number(),
  memberCount: z.number(),
});

export type TAdminChatRoom = z.infer<typeof ZAdminChatRoom>;

export const ZAdminChatRoomListResponse = z.object({
  rooms: z.array(ZAdminChatRoom),
  nextOffset: z.number().nullable(),
});

export type TAdminChatRoomListResponse = z.infer<typeof ZAdminChatRoomListResponse>;

export const ZChatAdminQuery = z.object({
  limit: z.coerce.number().int().optional(),
  offset: z.coerce.number().int().min(0).optional(),
});

export type TChatAdminQuery = z.infer<typeof ZChatAdminQuery>;

/** One page of active chat rooms, metadata only, oldest first. */
export async function listAdminChatRooms(
  db: TDb,
  query: TChatAdminQuery,
  at: number = Date.now(),
): Promise<TAdminChatRoomListResponse> {
  const limit = Math.min(Math.max(query.limit ?? DEFAULT_LIMIT, 1), MAX_LIMIT);
  const offset = Math.max(query.offset ?? 0, 0);

  const rows = await db
    .select({
      id: chatRooms.id,
      creatorId: chatRooms.creatorId,
      creatorEmail: users.email,
      createdAt: chatRooms.createdAt,
      expiresAt: chatRooms.expiresAt,
    })
    .from(chatRooms)
    .leftJoin(users, eq(chatRooms.creatorId, users.id))
    .where(and(eq(chatRooms.status, "active"), gt(chatRooms.expiresAt, at)))
    .orderBy(asc(chatRooms.createdAt), asc(chatRooms.id))
    .limit(limit)
    .offset(offset);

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

  return {
    rooms: rows.map((row) => ({
      id: row.id,
      creatorId: row.creatorId,
      creatorEmail: row.creatorEmail,
      createdAt: row.createdAt,
      expiresAt: row.expiresAt,
      memberCount: countByRoom.get(row.id) ?? 0,
    })),
    nextOffset: rows.length === limit ? offset + limit : null,
  };
}

/** zod issues -> the shared v1 VALIDATION envelope (plans/01-standards.md). */
function invalidQuery(error: z.ZodError): TErrorEnvelope {
  return validationError(
    error.issues.map((issue) => ({ path: issue.path.join("."), message: issue.message })),
  );
}

export const adminChatRoutes = new Hono<HonoAppEnv>();

/**
 * Per-route middleware, not `.use("*")`: these routers mount at `/` and a
 * wildcard middleware would leak into every sibling router's requests.
 */
const guard = [authMiddleware(), requireAdmin()] as const;

adminChatRoutes.get("/api/v1/admin/chat/rooms", ...guard, async (c) => {
  const parsed = ZChatAdminQuery.safeParse(c.req.query());
  if (!parsed.success) {
    return c.json(invalidQuery(parsed.error), ERROR_STATUS.VALIDATION);
  }

  const page = await listAdminChatRooms(getClient(c.env.DB), parsed.data);
  return c.json(ZAdminChatRoomListResponse.parse(page));
});
