import {
  applyD1Migrations,
  env,
  runDurableObjectAlarm,
  runInDurableObject,
  SELF,
} from "cloudflare:test";
import { afterEach, beforeAll, describe, expect, it, vi } from "vitest";
import { getClient } from "../src/db/client";
import { chatRoomMembers, sessions, users } from "../src/db/schema";
import { ChatRoom, ZChatSocketAttachment } from "../src/do/chat-room";
import { encodeBase64Url, ZChatErrorFrame, ZChatHello } from "../src/lib/chat-protocol";
import { genToken, hashToken } from "../src/lib/crypto";
import { create as createSession } from "../src/lib/sessions";
import { ZChatRoom } from "../src/routes/chat";
import type { TRole, TUser } from "../src/types";
import {
  attachClient,
  CHAT_BASE,
  connectClient,
  keyAnnounce,
  makeMsg,
  openWs,
  randomB64,
  recipientsFor,
  sleep,
  type TChatClient,
} from "./chat-helpers";

/**
 * WebSocket upgrade gate, wire protocol, relay, presence, limits and cleanup
 * through the real Worker -> Durable Object path (plans/sprint-2 contract).
 */

const BASE = CHAT_BASE;

const db = getClient(env.DB);

beforeAll(async () => {
  await applyD1Migrations(env.DB, env.TEST_MIGRATIONS);
});

const openClients: TChatClient[] = [];

afterEach(() => {
  for (const client of openClients.splice(0)) {
    try {
      client.ws.close();
    } catch {
      // already closed
    }
  }
});

async function seedUser(
  role: TRole = "user",
  emailPrefix = "ws",
): Promise<{
  readonly user: TUser;
  readonly token: string;
}> {
  const at = Date.now();
  const id = crypto.randomUUID();
  const user: TUser = {
    id,
    email: `${emailPrefix}-${id.slice(0, 8)}@test.dev`,
    githubLogin: null,
    name: `${emailPrefix} ${id.slice(0, 4)}`,
    role,
    createdAt: at,
    updatedAt: at,
  };
  await db.insert(users).values({ ...user, githubId: `sub-${id.slice(0, 8)}` });
  const session = await createSession(db, id);
  return { user, token: session.token };
}

async function createRoomApi(
  token: string,
  ttlSeconds = 600,
): Promise<ReturnType<typeof ZChatRoom.parse>> {
  const response = await SELF.fetch(`${BASE}/api/v1/chat/rooms`, {
    method: "POST",
    headers: { Authorization: `Bearer ${token}`, "Content-Type": "application/json" },
    body: JSON.stringify({ ttlSeconds }),
  });
  expect(response.status).toBe(201);
  return ZChatRoom.parse(await response.json());
}

async function addMemberApi(token: string, roomId: string, user: string): Promise<void> {
  const response = await SELF.fetch(`${BASE}/api/v1/chat/rooms/${roomId}/members`, {
    method: "POST",
    headers: { Authorization: `Bearer ${token}`, "Content-Type": "application/json" },
    body: JSON.stringify({ user }),
  });
  expect(response.status).toBe(201);
}

async function connect(
  token: string,
  roomId: string,
  options: { readonly auth?: "bearer" | "cookie"; readonly headers?: Record<string, string> } = {},
): Promise<TChatClient> {
  const { client } = await connectClient(token, roomId, options);
  openClients.push(client);
  return client;
}

type TRoomFixture = {
  readonly creator: { readonly user: TUser; readonly token: string };
  readonly members: Array<{ readonly user: TUser; readonly token: string }>;
  readonly room: ReturnType<typeof ZChatRoom.parse>;
};

async function setupRoom(memberCount = 1, ttlSeconds = 600): Promise<TRoomFixture> {
  const creator = await seedUser("user", "creator");
  const room = await createRoomApi(creator.token, ttlSeconds);
  const members: Array<{ readonly user: TUser; readonly token: string }> = [];
  for (let index = 0; index < memberCount; index += 1) {
    const member = await seedUser("user", `member${index}`);
    await addMemberApi(creator.token, room.id, member.user.email ?? "");
    members.push(member);
  }
  return { creator, members, room };
}

function firstHello(client: TChatClient) {
  return client.nextFrame((frame) => frame.type === "hello", "hello");
}

/** Wait for a client error frame with the given code. */
async function nextError(client: TChatClient, code: string): Promise<void> {
  const frame = await client.nextFrame(
    (candidate) => candidate.type === "error" && candidate.code === code,
    `error ${code}`,
  );
  const parsed = ZChatErrorFrame.safeParse(frame);
  expect(parsed.success).toBe(true);
  if (parsed.success) {
    expect(parsed.data.code).toBe(code);
  }
}

/**
 * Connect a member and announce its keys immediately (no hello wait: the test
 * consumes the hello itself with `firstHello` right after).
 */
function connectAndAnnounce(
  token: string,
  roomId: string,
): Promise<{
  readonly client: TChatClient;
  readonly sid: string;
  readonly key: ReturnType<typeof keyAnnounce>;
}> {
  return (async () => {
    const client = await connect(token, roomId);
    const key = keyAnnounce();
    client.send(key);
    return { client, sid: key.sid, key };
  })();
}

// ---------------------------------------------------------------------------
// Upgrade gate
// ---------------------------------------------------------------------------

describe("GET /api/v1/chat/rooms/:roomId/ws upgrade gate", () => {
  it("requires a session and a websocket upgrade", async () => {
    const { creator, members, room } = await setupRoom(1);
    const member = members[0];
    if (member === undefined) {
      throw new Error("fixture missing");
    }

    const unauth = await SELF.fetch(`${BASE}/api/v1/chat/rooms/${room.id}/ws`, {
      headers: { Upgrade: "websocket" },
    });
    expect(unauth.status).toBe(401);

    // Session token in the query string never authenticates.
    const queryToken = await SELF.fetch(
      `${BASE}/api/v1/chat/rooms/${room.id}/ws?token=${encodeURIComponent(creator.token)}`,
      { headers: { Upgrade: "websocket" } },
    );
    expect(queryToken.status).toBe(401);

    const noUpgrade = await SELF.fetch(`${BASE}/api/v1/chat/rooms/${room.id}/ws`, {
      headers: { Authorization: `Bearer ${creator.token}` },
    });
    expect(noUpgrade.status).toBe(426);

    const wrongUpgrade = await SELF.fetch(`${BASE}/api/v1/chat/rooms/${room.id}/ws`, {
      headers: { Authorization: `Bearer ${creator.token}`, Upgrade: "h2c" },
    });
    expect(wrongUpgrade.status).toBe(426);

    // Bearer works without Origin.
    const ok = await openWs(creator.token, room.id);
    expect(ok.status).toBe(101);
    const client = attachClient(ok);
    openClients.push(client);
    const hello = await firstHello(client);
    expect(hello.type).toBe("hello");

    // A member token works too.
    const memberOk = await openWs(member.token, room.id);
    expect(memberOk.status).toBe(101);
    openClients.push(attachClient(memberOk));
  });

  it("returns the same 404 for unknown, expired, closing and non-member rooms", async () => {
    const { creator, room } = await setupRoom(0);
    const outsider = await seedUser("user", "outsider");

    const unknown = await openWs(creator.token, crypto.randomUUID());
    expect(unknown.status).toBe(404);

    const nonMember = await openWs(outsider.token, room.id);
    expect(nonMember.status).toBe(404);

    const expiredRoom = await createRoomApi(creator.token);
    await env.DB.prepare("UPDATE chat_rooms SET expires_at = ? WHERE id = ?")
      .bind(Date.now() - 1, expiredRoom.id)
      .run();
    const expired = await openWs(creator.token, expiredRoom.id);
    expect(expired.status).toBe(404);

    const closingRoom = await createRoomApi(creator.token);
    await env.DB.prepare("UPDATE chat_rooms SET status = 'closing' WHERE id = ?")
      .bind(closingRoom.id)
      .run();
    const closing = await openWs(creator.token, closingRoom.id);
    expect(closing.status).toBe(404);
  });

  it("enforces exact Origin on cookie auth and on any request that carries Origin", async () => {
    const { creator, room } = await setupRoom(0);

    const cookieNoOrigin = await openWs(creator.token, room.id, { auth: "cookie" });
    expect(cookieNoOrigin.status).toBe(403);

    const cookieWrong = await openWs(creator.token, room.id, {
      auth: "cookie",
      headers: { Origin: "https://evil.test" },
    });
    expect(cookieWrong.status).toBe(403);

    const cookieOk = await openWs(creator.token, room.id, {
      auth: "cookie",
      headers: { Origin: BASE },
    });
    expect(cookieOk.status).toBe(101);
    const cookieClient = attachClient(cookieOk);
    openClients.push(cookieClient);
    expect((await firstHello(cookieClient)).type).toBe("hello");
    cookieClient.ws.close();

    const bearerWrong = await openWs(creator.token, room.id, {
      headers: { Origin: "https://evil.test" },
    });
    expect(bearerWrong.status).toBe(403);

    const bearerOkOrigin = await openWs(creator.token, room.id, {
      headers: { Origin: BASE },
    });
    expect(bearerOkOrigin.status).toBe(101);
    openClients.push(attachClient(bearerOkOrigin));
  });

  it("ignores spoofed internal identity headers from the client", async () => {
    const { creator, members, room } = await setupRoom(1);
    const member = members[0];
    if (member === undefined) {
      throw new Error("fixture missing");
    }

    const response = await openWs(member.token, room.id, {
      headers: {
        "X-Coon-User-Id": creator.user.id,
        "X-Coon-User-Name": "Spoofed",
        "X-Coon-User-Role": "creator",
        "X-Coon-Room-Id": crypto.randomUUID(),
        "X-Coon-Session-Expires-At": String(Date.now() + 10_000_000),
        "X-Coon-Room-Expires-At": String(Date.now() + 10_000_000),
      },
    });
    expect(response.status).toBe(101);
    const client = attachClient(response);
    openClients.push(client);
    const hello = await firstHello(client);
    if (hello.type !== "hello") {
      throw new Error("expected hello");
    }
    expect(hello.you.userId).toBe(member.user.id);
    expect(hello.you.name).toBe(member.user.name);
    expect(hello.you.role).toBe("member");
    expect(hello.roomId).toBe(room.id);
  });
});

// ---------------------------------------------------------------------------
// Hello, presence, keys, relay
// ---------------------------------------------------------------------------

describe("chat websocket protocol", () => {
  it("sends hello, broadcasts presence join/key, relays messages and acks", async () => {
    const { creator, members, room } = await setupRoom(2);
    const memberB = members[0];
    const memberC = members[1];
    if (memberB === undefined || memberC === undefined) {
      throw new Error("fixture missing");
    }

    const a = await connect(creator.token, room.id);
    const helloA = await firstHello(a);
    if (helloA.type !== "hello") {
      throw new Error("expected hello");
    }
    expect(helloA).toEqual({
      v: 1,
      type: "hello",
      roomId: room.id,
      expiresAt: room.expiresAt,
      you: {
        userId: creator.user.id,
        name: creator.user.name,
        role: "creator",
        connId: expect.any(String),
      },
      members: [],
      maxPlaintextBytes: 8192,
      maxMembers: 8,
    });

    const b = await connect(memberB.token, room.id);
    const helloB = await firstHello(b);
    if (helloB.type !== "hello") {
      throw new Error("expected hello");
    }
    expect(helloB.you.role).toBe("member");
    expect(helloB.members).toEqual([
      {
        userId: creator.user.id,
        name: creator.user.name,
        role: "creator",
        connId: helloA.you.connId,
      },
    ]);

    const joinB = await a.nextFrame((frame) => frame.type === "presence.join", "join B");
    expect(joinB).toEqual({
      v: 1,
      type: "presence.join",
      member: {
        userId: memberB.user.id,
        name: memberB.user.name,
        role: "member",
        connId: helloB.you.connId,
      },
    });

    const c = await connect(memberC.token, room.id);
    const helloC = await firstHello(c);
    if (helloC.type !== "hello") {
      throw new Error("expected hello");
    }
    expect(
      helloC.members.map((entry) => entry.userId).sort((left, right) => left.localeCompare(right)),
    ).toEqual([creator.user.id, memberB.user.id].sort((left, right) => left.localeCompare(right)));
    expect(await a.nextFrame((frame) => frame.type === "presence.join", "join C")).toBeDefined();
    expect(await b.nextFrame((frame) => frame.type === "presence.join", "join C")).toBeDefined();

    const keyA = keyAnnounce();
    a.send(keyA);
    const presenceKeyAOnB = await b.nextFrame(
      (frame) => frame.type === "presence.key",
      "presence.key A on B",
    );
    expect(presenceKeyAOnB).toEqual({
      v: 1,
      type: "presence.key",
      userId: creator.user.id,
      connId: helloA.you.connId,
      key: {
        sid: keyA.sid,
        hpkePub: keyA.hpkePub,
        sigPub: keyA.sigPub,
        sig: keyA.sig,
      },
    });
    expect(
      await c.nextFrame((frame) => frame.type === "presence.key", "presence.key A on C"),
    ).toEqual(presenceKeyAOnB);

    const keyB = keyAnnounce();
    b.send(keyB);
    await a.nextFrame(
      (frame) => frame.type === "presence.key" && frame.userId === memberB.user.id,
      "presence.key B on A",
    );

    // Message to keyed B only: B receives it, A gets ack, C receives nothing.
    const msg1 = makeMsg(recipientsFor([memberB.user.id]), keyA.sid, {
      n: 0,
      ts: 1_700_000_000_000,
      plaintextBytes: 128,
    });
    a.send(msg1);
    const relayed = await b.nextFrame((frame) => frame.type === "msg", "relay B");
    expect(relayed).toEqual({
      v: 1,
      type: "msg",
      from: creator.user.id,
      fromConnId: helloA.you.connId,
      msgId: msg1.msgId,
      sid: keyA.sid,
      n: 0,
      ts: 1_700_000_000_000,
      plaintextBytes: 128,
      to: msg1.to,
      sig: msg1.sig,
      at: expect.any(Number),
    });
    const ack = await a.nextFrame((frame) => frame.type === "ack", "ack msg1");
    expect(ack).toMatchObject({ v: 1, type: "ack", msgId: msg1.msgId });
    expect(c.frames.some((frame) => frame.type === "msg")).toBe(false);

    // C has not announced keys yet -> RECIPIENT_UNAVAILABLE, no fan-out.
    const msg2 = makeMsg(recipientsFor([memberB.user.id, memberC.user.id]), keyA.sid, { n: 1 });
    a.send(msg2);
    const unavailable = await a.nextFrame(
      (frame) => frame.type === "error" && frame.code === "RECIPIENT_UNAVAILABLE",
      "recipient unavailable C",
    );
    expect(unavailable).toMatchObject({ code: "RECIPIENT_UNAVAILABLE", ref: msg2.msgId });
    expect(b.frames.some((frame) => frame.type === "msg" && frame.msgId === msg2.msgId)).toBe(
      false,
    );

    // C announces keys; the next message fans out to both.
    const keyC = keyAnnounce();
    c.send(keyC);
    await b.nextFrame(
      (frame) => frame.type === "presence.key" && frame.userId === memberC.user.id,
      "presence.key C on B",
    );
    const msg3 = makeMsg(recipientsFor([memberB.user.id, memberC.user.id]), keyA.sid, { n: 2 });
    a.send(msg3);
    expect(
      await b.nextFrame((frame) => frame.type === "msg" && frame.msgId === msg3.msgId, "relay B 3"),
    ).toBeDefined();
    expect(
      await c.nextFrame((frame) => frame.type === "msg" && frame.msgId === msg3.msgId, "relay C 3"),
    ).toBeDefined();
    expect(
      await a.nextFrame((frame) => frame.type === "ack" && frame.msgId === msg3.msgId, "ack3"),
    ).toBeDefined();
  });

  it("replaces an existing socket for the same user with 4002", async () => {
    const { creator, members, room } = await setupRoom(1);
    const member = members[0];
    if (member === undefined) {
      throw new Error("fixture missing");
    }

    const a1 = await connect(creator.token, room.id);
    const helloA1 = await firstHello(a1);
    if (helloA1.type !== "hello") {
      throw new Error("expected hello");
    }
    const b = await connect(member.token, room.id);
    await firstHello(b);
    const keyA1 = keyAnnounce();
    a1.send(keyA1);
    await b.nextFrame((frame) => frame.type === "presence.key", "key A1");
    const keyB = keyAnnounce();
    b.send(keyB);
    await a1.nextFrame((frame) => frame.type === "presence.key", "key B on A1");

    const a2 = await connect(creator.token, room.id);
    const helloA2 = await firstHello(a2);
    if (helloA2.type !== "hello") {
      throw new Error("expected hello");
    }
    expect(helloA2.you.connId).not.toBe(helloA1.you.connId);

    const leave = await b.nextFrame(
      (frame) => frame.type === "presence.leave" && frame.userId === creator.user.id,
      "leave replaced",
    );
    expect(leave).toEqual({
      v: 1,
      type: "presence.leave",
      userId: creator.user.id,
      connId: helloA1.you.connId,
      reason: "replaced",
    });
    const closeA1 = await a1.waitClose();
    expect(closeA1.code).toBe(4002);

    // B is already keyed, so the new hello snapshot carries B's key; new A has none yet.
    expect(helloA2.members).toEqual([
      {
        userId: member.user.id,
        name: member.user.name,
        role: "member",
        connId: expect.any(String),
        key: expect.objectContaining({ sid: expect.any(String) }),
      },
    ]);

    const joinA2 = await b.nextFrame(
      (frame) => frame.type === "presence.join" && frame.member.userId === creator.user.id,
      "join A2",
    );
    expect(joinA2).toMatchObject({ member: { connId: helloA2.you.connId } });

    // New socket has not announced keys -> msg is BAD_FRAME.
    a2.send(makeMsg(recipientsFor([member.user.id]), keyA1.sid));
    await nextError(a2, "BAD_FRAME");
  });

  it("broadcasts presence.leave reason left on a normal client disconnect", async () => {
    const { creator, members, room } = await setupRoom(1);
    const member = members[0];
    if (member === undefined) {
      throw new Error("fixture missing");
    }
    const a = await connect(creator.token, room.id);
    await firstHello(a);
    const b = await connect(member.token, room.id);
    const helloB = await firstHello(b);
    if (helloB.type !== "hello") {
      throw new Error("expected hello");
    }
    await a.nextFrame((frame) => frame.type === "presence.join", "join B");

    b.ws.close(1000, "bye");
    const leave = await a.nextFrame((frame) => frame.type === "presence.leave", "leave left");
    expect(leave).toEqual({
      v: 1,
      type: "presence.leave",
      userId: member.user.id,
      connId: helloB.you.connId,
      reason: "left",
    });
  });

  it("closes a removed user's socket with 4004 and rejects later messages naming them", async () => {
    const { creator, members, room } = await setupRoom(1);
    const member = members[0];
    if (member === undefined) {
      throw new Error("fixture missing");
    }

    const a = await connectAndAnnounce(creator.token, room.id);
    const helloA = await firstHello(a.client);
    if (helloA.type !== "hello") {
      throw new Error("expected hello");
    }
    const b = await connectAndAnnounce(member.token, room.id);
    await firstHello(b.client);
    await a.client.nextFrame((frame) => frame.type === "presence.key", "key B on A");

    const removed = await SELF.fetch(
      `${BASE}/api/v1/chat/rooms/${room.id}/members/${member.user.id}`,
      { method: "DELETE", headers: { Authorization: `Bearer ${creator.token}` } },
    );
    expect(removed.status).toBe(200);

    const leave = await a.client.nextFrame(
      (frame) => frame.type === "presence.leave" && frame.userId === member.user.id,
      "leave removed",
    );
    expect(leave).toMatchObject({ reason: "removed" });
    const closeB = await b.client.waitClose();
    expect(closeB.code).toBe(4004);

    // Even though the recipient was just removed, naming them is rejected.
    a.client.send(makeMsg(recipientsFor([member.user.id]), a.sid));
    await nextError(a.client, "RECIPIENT_UNAVAILABLE");

    // Removed user can no longer upgrade.
    const reconnect = await openWs(member.token, room.id);
    expect(reconnect.status).toBe(404);
  });

  it("rejects recipient lists with non-members, offline members, self, unsorted or duplicate ids", async () => {
    const { creator, members, room } = await setupRoom(3);
    const memberB = members[0];
    const memberOffline = members[1];
    const memberNoKey = members[2];
    if (memberB === undefined || memberOffline === undefined || memberNoKey === undefined) {
      throw new Error("fixture missing");
    }

    const a = await connectAndAnnounce(creator.token, room.id);
    await firstHello(a.client);
    const b = await connectAndAnnounce(memberB.token, room.id);
    await firstHello(b.client);
    await a.client.nextFrame((frame) => frame.type === "presence.key", "key B on A");

    // Member connected without announcing a key.
    const noKey = await connect(memberNoKey.token, room.id);
    await firstHello(noKey);

    // Unknown non-member uuid.
    const stranger = crypto.randomUUID();
    a.client.send(makeMsg(recipientsFor([stranger]), a.sid));
    await nextError(a.client, "RECIPIENT_UNAVAILABLE");

    // Offline member (memberOffline has no socket at all).
    a.client.send(makeMsg(recipientsFor([memberOffline.user.id]), a.sid));
    await nextError(a.client, "RECIPIENT_UNAVAILABLE");

    // Connected member without a key.
    a.client.send(makeMsg(recipientsFor([memberNoKey.user.id]), a.sid));
    await nextError(a.client, "RECIPIENT_UNAVAILABLE");

    // The three recipient failures consumed the bad-frame budget; fresh socket for shape checks.
    const a2 = await connectAndAnnounce(creator.token, room.id);
    await firstHello(a2.client);
    await b.client.nextFrame(
      (frame) => frame.type === "presence.join" && frame.member.userId === creator.user.id,
      "join A2",
    );
    await b.client.nextFrame((frame) => frame.type === "presence.key", "key A2 on B");

    // Self recipient.
    a2.client.send(makeMsg(recipientsFor([creator.user.id]), a2.sid));
    await nextError(a2.client, "BAD_FRAME");

    // Unsorted recipients.
    const unsorted = makeMsg(recipientsFor([memberB.user.id, memberNoKey.user.id]), a2.sid);
    unsorted.to.reverse();
    a2.client.send(unsorted);
    await nextError(a2.client, "BAD_FRAME");

    // Duplicate recipients -> third rejection closes 4008.
    const duplicate = makeMsg(
      [
        { userId: memberB.user.id, ct: randomB64(64) },
        { userId: memberB.user.id, ct: randomB64(64) },
      ],
      a2.sid,
    );
    a2.client.send(duplicate);
    await nextError(a2.client, "BAD_FRAME");
    expect((await a2.client.waitClose()).code).toBe(4008);
  });

  it("rejects messages before key announcement, with a mismatched sid, or a duplicate announcement", async () => {
    const { creator, room } = await setupRoom(0);

    const a = await connect(creator.token, room.id);
    await firstHello(a);
    const sid = randomB64(16);
    a.send(makeMsg(recipientsFor([crypto.randomUUID()]), sid));
    await nextError(a, "BAD_FRAME");

    const a2 = await connect(creator.token, room.id);
    await firstHello(a2);
    const key = keyAnnounce();
    a2.send(key);
    // Second announcement on the same socket is BAD_FRAME.
    a2.send(keyAnnounce());
    await nextError(a2, "BAD_FRAME");

    // Mismatched sid in msg -> BAD_FRAME.
    a2.send(makeMsg(recipientsFor([crypto.randomUUID()]), randomB64(16)));
    await nextError(a2, "BAD_FRAME");
    // Third rejection -> RECIPIENT_UNAVAILABLE, then 4008.
    a2.send(makeMsg(recipientsFor([crypto.randomUUID()]), key.sid));
    await nextError(a2, "RECIPIENT_UNAVAILABLE");
    expect((await a2.waitClose()).code).toBe(4008);
  });
});

// ---------------------------------------------------------------------------
// Validation, limits, versions, rate
// ---------------------------------------------------------------------------

describe("chat frame validation and limits", () => {
  it("closes 4008 after three bad frames including binary, malformed JSON and arrays", async () => {
    const { creator, room } = await setupRoom(0);
    const a = await connect(creator.token, room.id);
    await firstHello(a);

    a.sendBinary(new Uint8Array([1, 2, 3]));
    await nextError(a, "BAD_FRAME");
    expect(a.closes).toEqual([]);
    a.sendRaw("{not json");
    await nextError(a, "BAD_FRAME");
    expect(a.closes).toEqual([]);
    a.sendRaw("[]");
    await nextError(a, "BAD_FRAME");
    expect((await a.waitClose()).code).toBe(4008);
  });

  it("returns BAD_FRAME for unknown fields, wrong types, bad version shapes and bad key lengths", async () => {
    const { creator, room } = await setupRoom(0);
    const a = await connect(creator.token, room.id);
    await firstHello(a);

    // Unknown frame type with v:1.
    a.send({ v: 1, type: "presence.join", member: { userId: creator.user.id } });
    await nextError(a, "BAD_FRAME");

    // Unknown extra key on key.announce.
    a.send({ ...keyAnnounce(), from: creator.user.id });
    await nextError(a, "BAD_FRAME");

    // Wrong sid length -> third rejection closes 4008.
    a.send({ ...keyAnnounce(), sid: randomB64(15) });
    await nextError(a, "BAD_FRAME");
    expect((await a.waitClose()).code).toBe(4008);

    const a2 = await connect(creator.token, room.id);
    await firstHello(a2);
    // Non-string payload values / missing fields.
    a2.send({ v: 1, type: "msg" });
    await nextError(a2, "BAD_FRAME");
    a2.send({ v: 1, type: "msg", n: -1, to: [] });
    await nextError(a2, "BAD_FRAME");
    a2.send({ ...keyAnnounce(), hpkePub: randomB64(31) });
    await nextError(a2, "BAD_FRAME");
    expect((await a2.waitClose()).code).toBe(4008);
  });

  it("returns UNSUPPORTED_VERSION and closes 4003 for wrong or missing v", async () => {
    const { creator, room } = await setupRoom(0);

    const wrongVersion = await connect(creator.token, room.id);
    await firstHello(wrongVersion);
    wrongVersion.send({ v: 2, type: "key.announce" });
    await nextError(wrongVersion, "UNSUPPORTED_VERSION");
    expect((await wrongVersion.waitClose()).code).toBe(4003);

    const missingVersion = await connect(creator.token, room.id);
    await firstHello(missingVersion);
    missingVersion.send({ type: "key.announce" });
    await nextError(missingVersion, "UNSUPPORTED_VERSION");
    expect((await missingVersion.waitClose()).code).toBe(4003);
  });

  it("returns TOO_LARGE for oversized frames, plaintextBytes, ciphertexts and recipient lists", async () => {
    const { creator, members, room } = await setupRoom(2);
    const memberA = members[0];
    const memberB = members[1];
    if (memberA === undefined || memberB === undefined) {
      throw new Error("fixture missing");
    }

    const a = await connectAndAnnounce(creator.token, room.id);
    await firstHello(a.client);
    const b = await connectAndAnnounce(memberA.token, room.id);
    const c = await connectAndAnnounce(memberB.token, room.id);
    await a.client.nextFrame((frame) => frame.type === "presence.key", "key B");
    await a.client.nextFrame((frame) => frame.type === "presence.key", "key C");

    // 1) Raw frame over 131072 UTF-8 bytes.
    a.client.sendRaw(`{"v":1,"type":"msg","pad":"${"a".repeat(131_072)}"}`);
    await nextError(a.client, "TOO_LARGE");

    // 2) plaintextBytes above 8192 (valid shape otherwise).
    a.client.send(makeMsg(recipientsFor([memberA.user.id]), a.sid, { plaintextBytes: 8193 }));
    await nextError(a.client, "TOO_LARGE");

    // 3) ciphertext over 8240 decoded bytes (third rejection closes 4008).
    a.client.send(makeMsg(recipientsFor([memberA.user.id], 8_241), a.sid));
    await nextError(a.client, "TOO_LARGE");
    expect((await a.client.waitClose()).code).toBe(4008);

    // Eight recipients (over the 7 cap) -> TOO_LARGE.
    const a2 = await connectAndAnnounce(creator.token, room.id);
    await firstHello(a2.client);
    const eight = Array.from({ length: 8 }, (_, index) => ({
      userId: `0000000${index}-0000-4000-8000-000000000000`,
      ct: randomB64(64),
    }));
    a2.client.send({
      ...makeMsg(recipientsFor([memberA.user.id]), a2.sid),
      to: eight,
    });
    await nextError(a2.client, "TOO_LARGE");

    // Ciphertext shorter than 48 bytes is malformed (BAD_FRAME), not TOO_LARGE.
    a2.client.send(makeMsg(recipientsFor([memberA.user.id], 47), a2.sid));
    await nextError(a2.client, "BAD_FRAME");
    // plaintextBytes over cap on same socket -> 3rd rejection closes 4008.
    a2.client.send(makeMsg(recipientsFor([memberA.user.id]), a2.sid, { plaintextBytes: 9000 }));
    await nextError(a2.client, "TOO_LARGE");
    expect((await a2.client.waitClose()).code).toBe(4008);

    // b and c remain healthy and received no bad messages.
    expect(b.client.frames.some((frame) => frame.type === "msg")).toBe(false);
    expect(c.client.frames.some((frame) => frame.type === "msg")).toBe(false);
  });

  it("rate limits a frame burst with RATE_LIMITED and closes 4008", async () => {
    const { creator, members, room } = await setupRoom(1);
    const member = members[0];
    if (member === undefined) {
      throw new Error("fixture missing");
    }

    const a = await connectAndAnnounce(creator.token, room.id);
    await firstHello(a.client);
    const b = await connectAndAnnounce(member.token, room.id);
    await firstHello(b.client);
    await a.client.nextFrame((frame) => frame.type === "presence.key", "key B on A");

    // The key announcement consumed one token: 9 remaining burst tokens.
    for (let index = 0; index < 9; index += 1) {
      a.client.send(
        makeMsg(recipientsFor([member.user.id]), a.sid, { n: index, msgId: randomB64(16) }),
      );
    }
    for (let index = 0; index < 9; index += 1) {
      await b.client.nextFrame((frame) => frame.type === "msg", `burst msg ${index}`);
    }

    a.client.send(makeMsg(recipientsFor([member.user.id]), a.sid, { n: 9 }));
    await nextError(a.client, "RATE_LIMITED");
    expect((await a.client.waitClose()).code).toBe(4008);
  });
});

// ---------------------------------------------------------------------------
// Expiry, extend, hibernation
// ---------------------------------------------------------------------------

describe("chat socket expiry and extend", () => {
  it("closes with room.closed expired and 4001 on a frame after room expiry", async () => {
    const { creator, room } = await setupRoom(0);
    const expiresAt = Date.now() + 400;
    await env.DB.prepare("UPDATE chat_rooms SET expires_at = ? WHERE id = ?")
      .bind(expiresAt, room.id)
      .run();
    const stub = env.CHAT_ROOM.get(env.CHAT_ROOM.idFromName(room.id));
    await stub.fetch(
      new Request("https://chat-room.internal/internal/extend", {
        method: "POST",
        headers: { "content-type": "application/json" },
        body: JSON.stringify({ expiresAt }),
      }),
    );

    const a = await connect(creator.token, room.id);
    await firstHello(a);
    await sleep(450);
    a.send(keyAnnounce());
    const closed = await a.nextFrame(
      (frame) => frame.type === "room.closed",
      "room.closed expired",
    );
    expect(closed).toEqual({ v: 1, type: "room.closed", reason: "expired" });
    expect((await a.waitClose()).code).toBe(4001);
  });

  it("closes 4001 on the next frame after the session expires", async () => {
    const creator = await seedUser("user", "sessionexp");
    const room = await createRoomApi(creator.token);
    const shortToken = genToken();
    await db.insert(sessions).values({
      tokenHash: await hashToken(shortToken),
      userId: creator.user.id,
      createdAt: Date.now() - 1_000,
      expiresAt: Date.now() + 500,
    });

    const a = await connect(shortToken, room.id);
    await firstHello(a);
    await sleep(550);
    a.send(keyAnnounce());
    await nextError(a, "ROOM_CLOSED");
    expect((await a.waitClose()).code).toBe(4001);
  });

  it("extend updates live socket attachments and the alarm", async () => {
    const { creator, room } = await setupRoom(0);
    const a = await connect(creator.token, room.id);
    await firstHello(a);

    const newTtl = 900;
    const response = await SELF.fetch(`${BASE}/api/v1/chat/rooms/${room.id}/extend`, {
      method: "POST",
      headers: { Authorization: `Bearer ${creator.token}`, "Content-Type": "application/json" },
      body: JSON.stringify({ ttlSeconds: newTtl }),
    });
    expect(response.status).toBe(200);
    const expectedExpiry = room.createdAt + newTtl * 1000;

    const stub = env.CHAT_ROOM.get(env.CHAT_ROOM.idFromName(room.id));
    const state = await runInDurableObject(stub, async (_instance, objectState) => ({
      alarm: await objectState.storage.getAlarm(),
      attachments: objectState.getWebSockets().map((ws) => ws.deserializeAttachment()),
    }));
    expect(state.alarm).toBe(expectedExpiry);
    expect(state.attachments).toHaveLength(1);
    expect(state.attachments[0]).toMatchObject({
      roomExpiresAt: expectedExpiry,
      userId: creator.user.id,
    });
  });

  it("rebuilds presence, keys and routing from attachments on a fresh object instance", async () => {
    const { creator, members, room } = await setupRoom(2);
    const memberB = members[0];
    const memberC = members[1];
    if (memberB === undefined || memberC === undefined) {
      throw new Error("fixture missing");
    }

    const a = await connectAndAnnounce(creator.token, room.id);
    await firstHello(a.client);
    const b = await connectAndAnnounce(memberB.token, room.id);
    await firstHello(b.client);
    await a.client.nextFrame((frame) => frame.type === "presence.key", "key B on A");

    // `evictDurableObject` deadlocks in this pool once two hibernatable sockets
    // exist, so hibernation is simulated by constructing a fresh ChatRoom over
    // the same DurableObjectState inside `runInDurableObject`: in-memory caches
    // start empty and every identity/key comes back from socket attachments.
    const stub = env.CHAT_ROOM.get(env.CHAT_ROOM.idFromName(room.id));
    const msg = makeMsg(recipientsFor([memberB.user.id]), a.sid, { n: 0 });
    const upgradeRequestForC = () => {
      const headers = new Headers();
      headers.set("Upgrade", "websocket");
      headers.set("Connection", "Upgrade");
      headers.set("X-Coon-Room-Id", room.id);
      headers.set("X-Coon-User-Id", memberC.user.id);
      headers.set("X-Coon-User-Name", encodeURIComponent(memberC.user.name ?? ""));
      headers.set("X-Coon-User-Role", "member");
      headers.set("X-Coon-Session-Expires-At", String(Date.now() + 86_400_000));
      headers.set("X-Coon-Room-Expires-At", String(room.expiresAt));
      return new Request("https://chat-room.internal/ws", { method: "GET", headers });
    };
    const freshResult = await runInDurableObject(stub, async (_instance, state) => {
      const fresh = new ChatRoom(state, env);
      const sockets = state.getWebSockets();
      const wsA = sockets.find((ws) => {
        const parsed = ZChatSocketAttachment.safeParse(ws.deserializeAttachment());
        return parsed.success && parsed.data.userId === creator.user.id;
      });
      if (wsA === undefined) {
        throw new Error("missing A socket attachment");
      }
      await fresh.webSocketMessage(wsA, JSON.stringify(msg));

      // Upgrade a third member through the fresh instance and capture its hello.
      const response = await fresh.fetch(upgradeRequestForC());
      const native = response.webSocket;
      if (native === null || native === undefined) {
        throw new Error("fresh instance did not return a WebSocket");
      }
      const helloText = await new Promise<string>((resolve, reject) => {
        const timer = setTimeout(() => reject(new Error("no hello from fresh instance")), 500);
        native.addEventListener("message", (event) => {
          if (typeof event.data === "string") {
            clearTimeout(timer);
            resolve(event.data);
          }
        });
        native.accept();
      });
      native.close();
      return { status: response.status, helloText };
    });
    expect(freshResult.status).toBe(101);
    const helloC = ZChatHello.parse(JSON.parse(freshResult.helloText));

    // Routing from the fresh instance reaches the hibernated B socket.
    const delivered = await b.client.nextFrame(
      (frame) => frame.type === "msg" && frame.msgId === msg.msgId,
      "msg on fresh instance",
    );
    expect(delivered).toMatchObject({ from: creator.user.id });
    await a.client.nextFrame(
      (frame) => frame.type === "ack" && frame.msgId === msg.msgId,
      "ack on fresh instance",
    );

    // Existing sockets see the rebuilt joiner's presence; hello has both keys.
    await a.client.nextFrame(
      (frame) => frame.type === "presence.join" && frame.member.userId === memberC.user.id,
      "join C from fresh instance",
    );
    expect(
      helloC.members.map((entry) => entry.userId).sort((left, right) => left.localeCompare(right)),
    ).toEqual([creator.user.id, memberB.user.id].sort((left, right) => left.localeCompare(right)));
    expect(helloC.members.every((entry) => entry.key !== undefined)).toBe(true);
  }, 15_000);
});

// ---------------------------------------------------------------------------
// Close / alarm cleanup and no content in storage or logs
// ---------------------------------------------------------------------------

describe("chat room close and alarm cleanup", () => {
  it("broadcasts room.closed, closes 4001, purges D1 and DO storage, and leaks no content", async () => {
    const { creator, members, room } = await setupRoom(1);
    const member = members[0];
    if (member === undefined) {
      throw new Error("fixture missing");
    }

    const sentinelBytes = new TextEncoder().encode("SENTINEL_PLAINTEXT_ffff0000");
    const padded = new Uint8Array(96);
    padded.set(sentinelBytes);
    const ct = encodeBase64Url(padded);
    const hpkePubMarker = randomB64(32);
    const msgId = randomB64(16);

    const logs: string[] = [];
    const logSpy = vi.spyOn(console, "log").mockImplementation((...args: unknown[]) => {
      logs.push(args.map((arg) => String(arg)).join(" "));
    });
    const errorSpy = vi.spyOn(console, "error").mockImplementation((...args: unknown[]) => {
      logs.push(args.map((arg) => String(arg)).join(" "));
    });

    try {
      const a = await connect(creator.token, room.id);
      await firstHello(a);
      const keyA = { ...keyAnnounce(), hpkePub: hpkePubMarker };
      a.send(keyA);
      const b = await connect(member.token, room.id);
      const helloB = await firstHello(b);
      if (helloB.type !== "hello") {
        throw new Error("expected hello");
      }
      expect(helloB.members[0]?.key).toMatchObject({ hpkePub: hpkePubMarker });
      const keyB = keyAnnounce();
      b.send(keyB);
      await a.nextFrame((frame) => frame.type === "presence.key", "key B on A");

      const msg = makeMsg([{ userId: member.user.id, ct }], keyA.sid, {
        msgId,
        n: 0,
        plaintextBytes: 64,
      });
      a.send(msg);
      const received = await b.nextFrame((frame) => frame.type === "msg", "sentinel msg");
      expect(received).toMatchObject({ msgId, to: [{ userId: member.user.id, ct }] });
      await a.nextFrame((frame) => frame.type === "ack", "sentinel ack");

      // No storage persistence while the room is live: D1 has metadata only,
      // DO KV/SQL carries only the alarm.
      const d1Dump = await dumpD1();
      expect(d1Dump).not.toContain(ct);
      expect(d1Dump).not.toContain("SENTINEL_PLAINTEXT_ffff0000");
      expect(d1Dump).not.toContain(msgId);
      expect(d1Dump).not.toContain(hpkePubMarker);

      const stub = env.CHAT_ROOM.get(env.CHAT_ROOM.idFromName(room.id));
      const liveStorage = await runInDurableObject(stub, async (_instance, state) => ({
        kv: [...(await state.storage.list()).entries()],
        alarm: await state.storage.getAlarm(),
        sockets: state.getWebSockets().length,
      }));
      expect(liveStorage.kv).toEqual([]);
      expect(liveStorage.alarm).toBe(room.expiresAt);
      expect(liveStorage.sockets).toBe(2);
      expect(JSON.stringify(liveStorage)).not.toContain(ct);

      // Creator closes; both sockets get room.closed then close 4001.
      const response = await SELF.fetch(`${BASE}/api/v1/chat/rooms/${room.id}/close`, {
        method: "POST",
        headers: { Authorization: `Bearer ${creator.token}` },
      });
      expect(response.status).toBe(200);

      for (const client of [a, b]) {
        const closed = await client.nextFrame(
          (frame) => frame.type === "room.closed",
          "room.closed",
        );
        expect(closed).toEqual({ v: 1, type: "room.closed", reason: "closed" });
        expect((await client.waitClose()).code).toBe(4001);
        try {
          client.ws.close();
        } catch {
          // already closing from the server side
        }
      }
      await sleep(50);

      expect(
        await env.DB.prepare("SELECT COUNT(*) AS n FROM chat_rooms WHERE id = ?")
          .bind(room.id)
          .first<{ n: number }>()
          .then((row) => row?.n ?? 0),
      ).toBe(0);
      expect(
        await env.DB.prepare("SELECT COUNT(*) AS n FROM chat_room_members WHERE room_id = ?")
          .bind(room.id)
          .first<{ n: number }>()
          .then((row) => row?.n ?? 0),
      ).toBe(0);

      const afterStorage = await runInDurableObject(stub, async (_instance, state) => ({
        kv: [...(await state.storage.list()).entries()],
        alarm: await state.storage.getAlarm(),
        sockets: state.getWebSockets().length,
        tables: state.storage.sql
          .exec<{ name: string }>("SELECT name FROM sqlite_master WHERE type = 'table'")
          .toArray()
          .map((row) => row.name),
      }));
      expect(afterStorage.kv).toEqual([]);
      expect(afterStorage.alarm).toBeNull();
      expect(afterStorage.sockets).toBe(0);
      expect(afterStorage.tables.filter((name) => !name.startsWith("_"))).toEqual([]);

      // Audit has only the create row; no content, ciphertext, keys or tokens.
      const audits = await db.select().from(chatRoomMembers);
      expect(audits.filter((row) => row.roomId === room.id)).toEqual([]);
      expect(logs.join("\n")).not.toContain(ct);
      expect(logs.join("\n")).not.toContain("SENTINEL_PLAINTEXT");
      expect(logs.join("\n")).not.toContain(hpkePubMarker);
      expect(logs.join("\n")).not.toContain(keyA.sig);
      expect(logs.join("\n")).not.toContain(creator.token);
    } finally {
      logSpy.mockRestore();
      errorSpy.mockRestore();
    }
  });

  it("admin force-close also ends live sockets and audits the actor", async () => {
    const { creator, room } = await setupRoom(0);
    const admin = await seedUser("admin", "wsadmin");

    const a = await connect(creator.token, room.id);
    await firstHello(a);

    const response = await SELF.fetch(`${BASE}/api/v1/chat/rooms/${room.id}/close`, {
      method: "POST",
      headers: { Authorization: `Bearer ${admin.token}` },
    });
    expect(response.status).toBe(200);
    const closed = await a.nextFrame((frame) => frame.type === "room.closed", "room.closed");
    expect(closed).toEqual({ v: 1, type: "room.closed", reason: "closed" });
    expect((await a.waitClose()).code).toBe(4001);

    const audit = await env.DB.prepare(
      "SELECT action, meta FROM audit_log WHERE actor_id = ? AND action = 'chat.room_closed'",
    )
      .bind(admin.user.id)
      .first<{ action: string; meta: string | null }>();
    expect(audit?.action).toBe("chat.room_closed");
    expect(JSON.parse(audit?.meta ?? "null")).toEqual({ roomId: room.id, reason: "admin" });
  });

  it("alarm cleanup broadcasts expired, closes 4001, purges rows and is idempotent", async () => {
    const { creator, room } = await setupRoom(0);
    const expiresAt = Date.now() + 400;
    await env.DB.prepare("UPDATE chat_rooms SET expires_at = ? WHERE id = ?")
      .bind(expiresAt, room.id)
      .run();
    const stub = env.CHAT_ROOM.get(env.CHAT_ROOM.idFromName(room.id));
    await stub.fetch(
      new Request("https://chat-room.internal/internal/extend", {
        method: "POST",
        headers: { "content-type": "application/json" },
        body: JSON.stringify({ expiresAt }),
      }),
    );

    const a = await connect(creator.token, room.id);
    await firstHello(a);

    expect(await runDurableObjectAlarm(stub)).toBe(true);
    const closed = await a.nextFrame((frame) => frame.type === "room.closed", "room.closed");
    expect(closed).toEqual({ v: 1, type: "room.closed", reason: "expired" });
    expect((await a.waitClose()).code).toBe(4001);
    try {
      a.ws.close();
    } catch {
      // already closing from the server side
    }
    await sleep(50);

    const roomRows = await env.DB.prepare("SELECT COUNT(*) AS n FROM chat_rooms WHERE id = ?")
      .bind(room.id)
      .first<{ n: number }>();
    const memberRows = await env.DB.prepare(
      "SELECT COUNT(*) AS n FROM chat_room_members WHERE room_id = ?",
    )
      .bind(room.id)
      .first<{ n: number }>();
    expect(roomRows?.n).toBe(0);
    expect(memberRows?.n).toBe(0);

    // A second alarm invocation is safe and leaves storage empty.
    const after = await runInDurableObject(stub, async (instance, state) => {
      await expect(instance.alarm()).resolves.toBeUndefined();
      return {
        alarm: await state.storage.getAlarm(),
        kv: [...(await state.storage.list()).entries()],
        sockets: state.getWebSockets().length,
      };
    });
    expect(after.alarm).toBeNull();
    expect(after.kv).toEqual([]);
    expect(after.sockets).toBe(0);
  });
});

/** Dumps every row of every D1 table as text for content-leak scans. */
async function dumpD1(): Promise<string> {
  const tables = await env.DB.prepare("SELECT name FROM sqlite_master WHERE type = 'table'").all<{
    name: string;
  }>();
  const parts: string[] = [];
  for (const table of tables.results ?? []) {
    if (table.name.startsWith("sqlite_") || table.name.startsWith("_cf")) {
      continue;
    }
    const rows = await env.DB.prepare(`SELECT * FROM "${table.name}"`).all();
    parts.push(JSON.stringify(rows.results ?? []));
  }
  return parts.join("\n");
}
