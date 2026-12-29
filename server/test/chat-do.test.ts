import { applyD1Migrations, env, runInDurableObject } from "cloudflare:test";
import { beforeAll, describe, expect, it, vi } from "vitest";
import { getClient } from "../src/db/client";
import { chatRoomMembers, chatRooms } from "../src/db/schema";
import type { ChatRoom } from "../src/do/chat-room";
import { CHAT_MAX_MEMBERS } from "../src/lib/chat-protocol";
import {
  attachClient,
  keyAnnounce,
  makeMsg,
  recipientsFor,
  type TChatClient,
} from "./chat-helpers";

/**
 * Direct Durable Object tests through the `CHAT_ROOM` binding: internal
 * endpoint validation, upgrade identity/expiry/capacity checks, member cache
 * invalidation, close-user on live sockets, socket error handling and cleanup.
 */

const db = getClient(env.DB);

beforeAll(async () => {
  await applyD1Migrations(env.DB, env.TEST_MIGRATIONS);
});

const openClients: TChatClient[] = [];

function track(client: TChatClient): TChatClient {
  openClients.push(client);
  return client;
}

async function fixture(
  options: { readonly members?: number; readonly expiresAt?: number } = {},
): Promise<{
  readonly roomId: string;
  readonly memberIds: string[];
  readonly expiresAt: number;
  readonly stub: DurableObjectStub<ChatRoom>;
}> {
  const at = Date.now();
  const roomId = crypto.randomUUID();
  const expiresAt = options.expiresAt ?? at + 600_000;
  const creatorId = crypto.randomUUID();
  const memberIds = [creatorId];
  for (let index = 1; index < (options.members ?? 1); index += 1) {
    memberIds.push(crypto.randomUUID());
  }
  await db.insert(chatRooms).values({
    id: roomId,
    creatorId,
    status: "active",
    createdAt: at,
    expiresAt,
  });
  await db.insert(chatRoomMembers).values(
    memberIds.map((userId, index) => ({
      roomId,
      userId,
      addedBy: creatorId,
      addedAt: at + index,
    })),
  );
  const stub = env.CHAT_ROOM.get(env.CHAT_ROOM.idFromName(roomId));
  await internalPost(stub, "/internal/arm", { expiresAt });
  return { roomId, memberIds, expiresAt, stub };
}

async function internalPost(
  stub: DurableObjectStub<ChatRoom>,
  path: string,
  body: unknown,
): Promise<Response> {
  return await stub.fetch(
    new Request(`https://chat-room.internal${path}`, {
      method: "POST",
      headers: { "content-type": "application/json" },
      body: typeof body === "string" ? body : JSON.stringify(body),
    }),
  );
}

function upgradeHeaders(
  roomId: string,
  userId: string,
  options: {
    readonly role?: "creator" | "member";
    readonly name?: string;
    readonly roomExpiresAt?: number;
    readonly sessionExpiresAt?: number;
    readonly omit?: readonly string[];
    readonly override?: Readonly<Record<string, string>>;
  } = {},
): Headers {
  const now = Date.now();
  const headers = new Headers();
  headers.set("Upgrade", "websocket");
  headers.set("Connection", "Upgrade");
  headers.set("X-Coon-Room-Id", roomId);
  headers.set("X-Coon-User-Id", userId);
  headers.set("X-Coon-User-Name", encodeURIComponent(options.name ?? "Direct User"));
  headers.set("X-Coon-User-Role", options.role ?? "member");
  headers.set("X-Coon-Session-Expires-At", String(options.sessionExpiresAt ?? now + 86_400_000));
  headers.set("X-Coon-Room-Expires-At", String(options.roomExpiresAt ?? now + 600_000));
  for (const name of options.omit ?? []) {
    headers.delete(name);
  }
  for (const [name, value] of Object.entries(options.override ?? {})) {
    headers.set(name, value);
  }
  return headers;
}

async function directUpgrade(
  stub: DurableObjectStub<ChatRoom>,
  headers: Headers,
): Promise<Response> {
  return await stub.fetch(new Request("https://chat-room.internal/ws", { method: "GET", headers }));
}

async function connectDirect(
  stub: DurableObjectStub<ChatRoom>,
  roomId: string,
  userId: string,
  options: {
    readonly role?: "creator" | "member";
    readonly name?: string;
  } = {},
): Promise<TChatClient> {
  const response = await directUpgrade(stub, upgradeHeaders(roomId, userId, options));
  if (response.status !== 101) {
    throw new Error(`direct upgrade failed: ${response.status}`);
  }
  const client = track(attachClient(response));
  await client.nextFrame((frame) => frame.type === "hello", "hello");
  return client;
}

describe("ChatRoom internal endpoints", () => {
  it("validates request bodies and handles unknown paths", async () => {
    const { roomId, memberIds, stub } = await fixture();
    const memberId = memberIds[0] ?? crypto.randomUUID();

    expect((await internalPost(stub, "/internal/arm", {})).status).toBe(400);
    expect((await internalPost(stub, "/internal/arm", "not-json")).status).toBe(400);
    expect((await internalPost(stub, "/internal/extend", { expiresAt: "nope" })).status).toBe(400);
    expect((await internalPost(stub, "/internal/close", { reason: "nope" })).status).toBe(400);
    expect((await internalPost(stub, "/internal/close-user", { userId: "bad" })).status).toBe(400);

    expect(
      (await stub.fetch(new Request("https://chat-room.internal/internal/invalidate"))).status,
    ).toBe(404);
    expect((await stub.fetch(new Request("https://chat-room.internal/nope"))).status).toBe(404);

    const invalidate = await internalPost(stub, "/internal/invalidate", {});
    expect(invalidate.status).toBe(200);
    expect(await invalidate.json()).toEqual({ ok: true });

    const unknownUser = await internalPost(stub, "/internal/close-user", {
      userId: crypto.randomUUID(),
    });
    expect(unknownUser.status).toBe(200);

    const newExpiry = Date.now() + 900_000;
    const extend = await internalPost(stub, "/internal/extend", { expiresAt: newExpiry });
    expect(extend.status).toBe(200);
    expect(
      await runInDurableObject(stub, async (_instance, state) => await state.storage.getAlarm()),
    ).toBe(newExpiry);

    const rearm = await internalPost(stub, "/internal/arm", { expiresAt: newExpiry });
    expect(rearm.status).toBe(200);

    // Explicit close with the expired reason cleans rows and storage.
    const live = await connectDirect(stub, roomId, memberId);
    expect(
      await runInDurableObject(stub, async (_instance, state) => state.getWebSockets().length),
    ).toBe(1);
    const close = await internalPost(stub, "/internal/close", { reason: "expired" });
    expect(close.status).toBe(200);
    expect(await close.json()).toEqual({ ok: true });
    const closed = await live.nextFrame((frame) => frame.type === "room.closed", "room.closed");
    expect(closed).toEqual({ v: 1, type: "room.closed", reason: "expired" });
    expect((await live.waitClose()).code).toBe(4001);
    live.ws.close();

    const roomRows = await env.DB.prepare("SELECT COUNT(*) AS n FROM chat_rooms WHERE id = ?")
      .bind(roomId)
      .first<{ n: number }>();
    const memberRows = await env.DB.prepare(
      "SELECT COUNT(*) AS n FROM chat_room_members WHERE room_id = ?",
    )
      .bind(roomId)
      .first<{ n: number }>();
    expect(roomRows?.n).toBe(0);
    expect(memberRows?.n).toBe(0);
  });
});

describe("ChatRoom direct upgrade checks", () => {
  it("rejects non-upgrade requests, bad identity headers, expired rooms/sessions, non-members and full rooms", async () => {
    const { roomId, memberIds, stub } = await fixture();
    const memberId = memberIds[0] ?? crypto.randomUUID();

    // Missing Upgrade header -> 426.
    const plainHeaders = upgradeHeaders(roomId, memberId);
    plainHeaders.delete("Upgrade");
    plainHeaders.delete("Connection");
    const plain = await stub.fetch(
      new Request("https://chat-room.internal/ws", { headers: plainHeaders }),
    );
    expect(plain.status).toBe(426);

    const cases: Array<readonly [Headers, number]> = [
      [upgradeHeaders(roomId, memberId, { omit: ["X-Coon-User-Id"] }), 400],
      [upgradeHeaders(roomId, memberId, { override: { "X-Coon-User-Id": "not-a-uuid" } }), 400],
      [upgradeHeaders(roomId, memberId, { override: { "X-Coon-User-Role": "owner" } }), 400],
      [upgradeHeaders(crypto.randomUUID(), memberId), 400],
      [upgradeHeaders(roomId, memberId, { override: { "X-Coon-Session-Expires-At": "abc" } }), 400],
      [upgradeHeaders(roomId, crypto.randomUUID()), 404],
      [upgradeHeaders(roomId, memberId, { roomExpiresAt: Date.now() - 1 }), 404],
      [upgradeHeaders(roomId, memberId, { sessionExpiresAt: Date.now() - 1 }), 404],
    ];
    for (const [headers, status] of cases) {
      const response = await directUpgrade(stub, headers);
      expect(response.status).toBe(status);
    }

    // A valid direct upgrade succeeds and starts with hello.
    const client = await connectDirect(stub, roomId, memberId, { role: "creator", name: "A" });
    expect(client.frames[0]).toMatchObject({
      type: "hello",
      you: { userId: memberId, role: "creator" },
    });
    client.ws.close();

    // Over-capacity membership rows (9) are rejected defensively with 503.
    const full = await fixture({ members: CHAT_MAX_MEMBERS + 1 });
    const fullMember = full.memberIds[0] ?? crypto.randomUUID();
    const before = await directUpgrade(full.stub, upgradeHeaders(full.roomId, fullMember));
    expect(before.status).toBe(503);
    // Invalidate makes the count current even if a cache existed earlier.
    await internalPost(full.stub, "/internal/invalidate", {});
    const after = await directUpgrade(full.stub, upgradeHeaders(full.roomId, fullMember));
    expect(after.status).toBe(503);
  });
});

describe("ChatRoom member cache and close-user", () => {
  it("uses the short member cache, refreshes after invalidation, and closes removed sockets", async () => {
    const { roomId, memberIds, stub } = await fixture({ members: 2 });
    const userA = memberIds[0] ?? crypto.randomUUID();
    const userB = memberIds[1] ?? crypto.randomUUID();

    const a = await connectDirect(stub, roomId, userA, { role: "creator", name: "A" });
    const b = await connectDirect(stub, roomId, userB, { role: "member", name: "B" });
    await a.nextFrame((frame) => frame.type === "presence.join", "join B");
    const keyA = keyAnnounce();
    a.send(keyA);
    await b.nextFrame((frame) => frame.type === "presence.key", "key A on B");
    const keyB = keyAnnounce();
    b.send(keyB);
    await a.nextFrame((frame) => frame.type === "presence.key", "key B on A");

    // Delete B's membership behind the DO's back: within the 5s cache window,
    // the relay still sees B as an authorized member.
    await env.DB.prepare("DELETE FROM chat_room_members WHERE room_id = ? AND user_id = ?")
      .bind(roomId, userB)
      .run();

    const msg1 = makeMsg(recipientsFor([userB]), keyA.sid, { n: 0 });
    a.send(msg1);
    const delivered = await b.nextFrame(
      (frame) => frame.type === "msg" && frame.msgId === msg1.msgId,
      "cached relay",
    );
    expect(delivered).toMatchObject({ from: userA });
    await a.nextFrame((frame) => frame.type === "ack", "cached ack");

    // Invalidation forces a D1 reload; B is no longer a member.
    const invalidate = await internalPost(stub, "/internal/invalidate", {});
    expect(invalidate.status).toBe(200);
    const msg2 = makeMsg(recipientsFor([userB]), keyA.sid, { n: 1 });
    a.send(msg2);
    const rejection = await a.nextFrame(
      (frame) => frame.type === "error" && frame.code === "RECIPIENT_UNAVAILABLE",
      "recipient unavailable",
    );
    expect(rejection).toMatchObject({ code: "RECIPIENT_UNAVAILABLE", ref: msg2.msgId });

    // close-user carries the removal reason to other sockets and closes 4004.
    const closeUser = await internalPost(stub, "/internal/close-user", { userId: userB });
    expect(closeUser.status).toBe(200);
    const leave = await a.nextFrame(
      (frame) => frame.type === "presence.leave" && frame.userId === userB,
      "leave removed",
    );
    expect(leave).toMatchObject({ reason: "removed" });
    expect((await b.waitClose()).code).toBe(4004);
  });
});

describe("ChatRoom webSocketError", () => {
  it("logs only the event name and closes the socket with 4008", async () => {
    const { roomId, memberIds, stub } = await fixture();
    const memberId = memberIds[0] ?? crypto.randomUUID();
    const client = await connectDirect(stub, roomId, memberId, { role: "creator", name: "A" });

    const logs: string[] = [];
    const spy = vi.spyOn(console, "log").mockImplementation((...args: unknown[]) => {
      logs.push(args.map((arg) => String(arg)).join(" "));
    });
    try {
      await runInDurableObject(stub, async (instance, state) => {
        const ws = state.getWebSockets()[0];
        if (ws === undefined) {
          throw new Error("missing socket");
        }
        await instance.webSocketError(ws, new Error("SENTINEL_BOOM"));
      });
      expect((await client.waitClose()).code).toBe(4008);
      expect(logs.join("\n")).toContain("chat_ws_error");
      expect(logs.join("\n")).not.toContain("SENTINEL_BOOM");
    } finally {
      spy.mockRestore();
    }
  });
});
