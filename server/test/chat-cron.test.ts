import { applyD1Migrations, env, runInDurableObject } from "cloudflare:test";
import { beforeAll, describe, expect, it, vi } from "vitest";
import { getClient } from "../src/db/client";
import { chatRoomMembers, chatRooms } from "../src/db/schema";
import type { ChatRoom } from "../src/do/chat-room";
import type { TWorkerEnv } from "../src/env";
import { scheduled } from "../src/index";

/**
 * Daily cron backstop for chat rooms (contract "Daily cron backstop"): expired
 * and closing rows are swept through DO cleanup with a Worker-side purge
 * fallback, while active rooms stay intact. Logs carry counts and event names
 * only.
 */

const db = getClient(env.DB);

beforeAll(async () => {
  await applyD1Migrations(env.DB, env.TEST_MIGRATIONS);
});

async function insertRoom(
  status: "active" | "closing",
  expiresAt: number,
  memberCount: number,
): Promise<{ readonly roomId: string; readonly creatorId: string }> {
  const at = Date.now();
  const roomId = crypto.randomUUID();
  const creatorId = crypto.randomUUID();
  await db.insert(chatRooms).values({
    id: roomId,
    creatorId,
    status,
    createdAt: at - 1_000,
    expiresAt,
  });
  for (let index = 0; index < memberCount; index += 1) {
    await db.insert(chatRoomMembers).values({
      roomId,
      userId: index === 0 ? creatorId : crypto.randomUUID(),
      addedBy: creatorId,
      addedAt: at,
    });
  }
  return { roomId, creatorId };
}

async function arm(roomId: string, expiresAt: number): Promise<DurableObjectStub> {
  const stub = env.CHAT_ROOM.get(env.CHAT_ROOM.idFromName(roomId));
  await stub.fetch(
    new Request("https://chat-room.internal/internal/arm", {
      method: "POST",
      headers: { "content-type": "application/json" },
      body: JSON.stringify({ expiresAt }),
    }),
  );
  return stub;
}

async function runScheduled(namespace: DurableObjectNamespace<ChatRoom> = env.CHAT_ROOM) {
  const workerEnv: TWorkerEnv = { DB: env.DB, CHAT_ROOM: namespace };
  await scheduled({ cron: "0 3 * * *", scheduledTime: Date.now() }, workerEnv, {
    waitUntil: () => undefined,
  });
}

async function rowsFor(roomId: string): Promise<{
  readonly rooms: number;
  readonly members: number;
}> {
  const room = await env.DB.prepare("SELECT COUNT(*) AS n FROM chat_rooms WHERE id = ?")
    .bind(roomId)
    .first<{ n: number }>();
  const members = await env.DB.prepare(
    "SELECT COUNT(*) AS n FROM chat_room_members WHERE room_id = ?",
  )
    .bind(roomId)
    .first<{ n: number }>();
  return { rooms: room?.n ?? 0, members: members?.n ?? 0 };
}

/**
 * Broken namespace proxy for the Worker fallback path: every internal DO call
 * fails, so the Worker's own purge must delete the leftover rows.
 */
function brokenNamespace(): DurableObjectNamespace<ChatRoom> {
  return new Proxy(env.CHAT_ROOM, {
    get(target, prop, receiver) {
      if (prop === "get") {
        return (): DurableObjectStub<ChatRoom> => {
          throw new Error("durable object unavailable");
        };
      }
      return Reflect.get(target, prop, receiver);
    },
  });
}

describe("scheduled chat room sweep", () => {
  it("sweeps expired and closing rooms, keeps active ones, and cleans DO alarms/storage", async () => {
    const now = Date.now();
    const expired = await insertRoom("active", now - 1_000, 2);
    const closing = await insertRoom("closing", now + 600_000, 1);
    const active = await insertRoom("active", now + 600_000, 2);

    const expiredStub = await arm(expired.roomId, now + 600_000);
    await arm(active.roomId, now + 600_000);

    const logs: string[] = [];
    const spy = vi.spyOn(console, "log").mockImplementation((...args: unknown[]) => {
      logs.push(args.map((arg) => String(arg)).join(" "));
    });
    try {
      await runScheduled();
    } finally {
      spy.mockRestore();
    }

    expect(await rowsFor(expired.roomId)).toEqual({ rooms: 0, members: 0 });
    expect(await rowsFor(closing.roomId)).toEqual({ rooms: 0, members: 0 });
    expect(await rowsFor(active.roomId)).toEqual({ rooms: 1, members: 2 });

    const expiredState = await runInDurableObject(expiredStub, async (_instance, state) => ({
      alarm: await state.storage.getAlarm(),
      kv: [...(await state.storage.list()).entries()],
      sockets: state.getWebSockets().length,
    }));
    expect(expiredState.alarm).toBeNull();
    expect(expiredState.kv).toEqual([]);
    expect(expiredState.sockets).toBe(0);

    const activeStub = env.CHAT_ROOM.get(env.CHAT_ROOM.idFromName(active.roomId));
    const activeAlarm = await runInDurableObject(
      activeStub,
      async (_instance, state) => await state.storage.getAlarm(),
    );
    expect(activeAlarm).not.toBeNull();

    const sweepLog = logs
      .map((line) => {
        try {
          return JSON.parse(line) as unknown;
        } catch {
          return null;
        }
      })
      .find(
        (entry): entry is { readonly event: string; readonly swept: number } =>
          typeof entry === "object" &&
          entry !== null &&
          "event" in entry &&
          entry.event === "chat_cron_cleanup",
      );
    expect(sweepLog).toMatchObject({ event: "chat_cron_cleanup", failed: 0 });
    if (sweepLog !== undefined) {
      expect(Object.keys(sweepLog).sort()).toEqual(["cleaned", "event", "failed", "swept"]);
    }
    const joinedLogs = logs.join("\n");
    expect(joinedLogs).not.toContain(expired.roomId);
    expect(joinedLogs).not.toContain(closing.roomId);
    expect(joinedLogs).not.toContain(active.roomId);
  });

  it("purges leftover members and room rows when DO cleanup is unreachable", async () => {
    const now = Date.now();
    const expired = await insertRoom("active", now - 1_000, 2);
    const closing = await insertRoom("closing", now - 1_000, 2);

    const logs: string[] = [];
    const spy = vi.spyOn(console, "log").mockImplementation((...args: unknown[]) => {
      logs.push(args.map((arg) => String(arg)).join(" "));
    });
    try {
      await runScheduled(brokenNamespace());
    } finally {
      spy.mockRestore();
    }

    expect(await rowsFor(expired.roomId)).toEqual({ rooms: 0, members: 0 });
    expect(await rowsFor(closing.roomId)).toEqual({ rooms: 0, members: 0 });

    const joinedLogs = logs.join("\n");
    expect(joinedLogs).toContain("chat_cron_do_cleanup_failed");
    expect(joinedLogs).toContain("chat_cron_cleanup");
    expect(joinedLogs).not.toContain(expired.roomId);
    expect(joinedLogs).not.toContain(closing.roomId);
    const cleanupEvents = logs.filter((line) => line.includes("chat_cron_do_cleanup_failed"));
    expect(cleanupEvents.length).toBeGreaterThanOrEqual(2);
  });
});
