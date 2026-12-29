import { eq } from "drizzle-orm";
import type { TDb } from "../db/client";
import { chatRoomMembers, chatRooms } from "../db/schema";

/**
 * Shared chat room purge: deletes membership rows and the room row in one D1
 * batch (D1 does not enforce foreign keys). Every cleanup path — the Durable
 * Object close/alarm and the daily cron backstop — calls this one function so
 * no path can forget a table (design section 7.3).
 */
export async function purgeRoom(db: TDb, roomId: string): Promise<void> {
  await db.batch([
    db.delete(chatRoomMembers).where(eq(chatRoomMembers.roomId, roomId)),
    db.delete(chatRooms).where(eq(chatRooms.id, roomId)),
  ]);
}

/** Current active member user IDs of a room — the DO's authorization cache source. */
export async function loadRoomMemberIds(db: TDb, roomId: string): Promise<string[]> {
  const rows = await db
    .select({ userId: chatRoomMembers.userId })
    .from(chatRoomMembers)
    .where(eq(chatRoomMembers.roomId, roomId));
  return rows.map((row) => row.userId);
}

/** Counts rows for capacity checks (`chat.room_members` cap is 8). */
export async function countRoomMembers(db: TDb, roomId: string): Promise<number> {
  const rows = await loadRoomMemberIds(db, roomId);
  return rows.length;
}
