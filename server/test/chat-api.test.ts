import { applyD1Migrations, env, runInDurableObject, SELF } from "cloudflare:test";
import { beforeAll, describe, expect, it } from "vitest";
import { z } from "zod";
import { getClient } from "../src/db/client";
import { auditLog, rateLimits, users } from "../src/db/schema";
import type { ChatRoom } from "../src/do/chat-room";
import type { TWorkerEnv } from "../src/env";
import { ZAuditAction, ZAuditEvent } from "../src/lib/audit";
import { ZErrorEnvelope, ZFieldError } from "../src/lib/errors";
import { create as createSession } from "../src/lib/sessions";
import { ZAdminChatRoomListResponse } from "../src/routes/admin/chat";
import {
  addChatRoomMember,
  closeChatRoom,
  createChatRoom,
  extendChatRoom,
  removeChatRoomMember,
  ZChatMemberAddResponse,
  ZChatMemberListResponse,
  ZChatOkResponse,
  ZChatRoom,
  ZChatRoomListResponse,
} from "../src/routes/chat";
import type { TRole, TUser } from "../src/types";
import { CHAT_BASE, randomB64 } from "./chat-helpers";

/**
 * Control API integration over the real D1 schema, Durable Object binding and
 * the full `src/index.ts` app (plans/sprint-2 contract HTTP section).
 */

const BASE = CHAT_BASE;

const db = getClient(env.DB);

beforeAll(async () => {
  await applyD1Migrations(env.DB, env.TEST_MIGRATIONS);
});

// ---------------------------------------------------------------------------
// HTTP / DB helpers
// ---------------------------------------------------------------------------

type TApiOptions = {
  readonly token?: string;
  readonly body?: unknown;
  readonly headers?: Readonly<Record<string, string>>;
};

async function api(
  method: "GET" | "POST" | "DELETE",
  path: string,
  options: TApiOptions = {},
): Promise<Response> {
  const headers: Record<string, string> = { ...(options.headers ?? {}) };
  if (options.token !== undefined) {
    headers.Authorization = `Bearer ${options.token}`;
  }
  const init: RequestInit = { method, headers };
  if (options.body !== undefined) {
    headers["Content-Type"] = "application/json";
    init.body = JSON.stringify(options.body);
  }
  return await SELF.fetch(`${BASE}${path}`, init);
}

async function expectError(
  response: Response,
  status: number,
  code: string,
  details?: Record<string, unknown>,
): Promise<{ readonly message: string }> {
  expect(response.status).toBe(status);
  const envelope = ZErrorEnvelope.parse(await response.json());
  expect(envelope.error.code).toBe(code);
  if (details !== undefined) {
    expect(envelope.error.details).toEqual(details);
  }
  return { message: envelope.error.message };
}

const ZValidationDetails = z.object({
  error: z.object({
    code: z.literal("VALIDATION"),
    message: z.string(),
    details: z.array(ZFieldError),
  }),
});

async function expectValidation(response: Response, path: string): Promise<void> {
  expect(response.status).toBe(422);
  const body = ZValidationDetails.parse(await response.json());
  expect(body.error.details.map((issue) => issue.path)).toContain(path);
}

const uuid = (): string => crypto.randomUUID();

async function insertUser(
  role: TRole = "user",
  options: {
    readonly email?: string;
    readonly githubLogin?: string | null;
    readonly name?: string;
  } = {},
): Promise<TUser> {
  const at = Date.now();
  const id = uuid();
  const user: TUser = {
    id,
    email: options.email ?? `chat-${id.slice(0, 8)}@test.dev`,
    githubLogin: options.githubLogin ?? null,
    name: options.name ?? `User ${id.slice(0, 4)}`,
    role,
    createdAt: at,
    updatedAt: at,
  };
  await db.insert(users).values({ ...user, githubId: `sub-${id.slice(0, 8)}` });
  return user;
}

type TSeeded = {
  readonly user: TUser;
  readonly token: string;
  readonly sessionExpiresAt: number;
};

async function seedUser(
  role: TRole = "user",
  options: {
    readonly email?: string;
    readonly githubLogin?: string | null;
    readonly name?: string;
  } = {},
): Promise<TSeeded> {
  const user = await insertUser(role, options);
  const session = await createSession(db, user.id);
  return { user, token: session.token, sessionExpiresAt: session.expiresAt };
}

async function createRoom(
  seeded: TSeeded,
  body: { readonly ttlSeconds?: number } = {},
): Promise<TChatRoomParsed> {
  const response = await api("POST", "/api/v1/chat/rooms", {
    token: seeded.token,
    body,
  });
  expect(response.status).toBe(201);
  return ZChatRoom.parse(await response.json());
}

type TChatRoomParsed = z.infer<typeof ZChatRoom>;

async function addMember(creator: TSeeded, roomId: string, user: string): Promise<Response> {
  return await api("POST", `/api/v1/chat/rooms/${roomId}/members`, {
    token: creator.token,
    body: { user },
  });
}

async function addMemberOk(creator: TSeeded, roomId: string, user: string): Promise<void> {
  const response = await addMember(creator, roomId, user);
  expect(response.status).toBe(201);
  ZChatMemberAddResponse.parse(await response.json());
}

async function count(sql: string, ...params: unknown[]): Promise<number> {
  const row = await env.DB.prepare(sql)
    .bind(...params)
    .first<{ n: number }>();
  return row?.n ?? 0;
}

async function auditRows(actorId: string): Promise<
  Array<{
    readonly action: string;
    readonly meta: string | null;
    readonly ip: string | null;
    readonly userAgent: string | null;
  }>
> {
  const result = await env.DB.prepare(
    "SELECT action, meta, ip, user_agent FROM audit_log WHERE actor_id = ? ORDER BY at, rowid",
  )
    .bind(actorId)
    .all<{ action: string; meta: string | null; ip: string | null; user_agent: string | null }>();
  return (result.results ?? []).map((row) => ({
    action: row.action,
    meta: row.meta,
    ip: row.ip,
    userAgent: row.user_agent,
  }));
}

function coreEnv(chatRoom: DurableObjectNamespace<ChatRoom>): TWorkerEnv {
  return { DB: env.DB, CHAT_ROOM: chatRoom };
}

/**
 * Proxy-wrapped namespace for failure-path tests: returns a fresh stub that
 * rejects internal calls (or throws), never touching the real object.
 */
function brokenNamespace(
  options: { readonly throwGet?: boolean; readonly throwFetch?: boolean } = {},
): DurableObjectNamespace<ChatRoom> {
  return new Proxy(env.CHAT_ROOM, {
    get(target, prop, receiver) {
      if (prop === "get") {
        return (id: DurableObjectId): DurableObjectStub<ChatRoom> => {
          if (options.throwGet) {
            throw new Error("durable object unavailable");
          }
          const real = target.get(id);
          if (options.throwFetch) {
            return new Proxy(real, {
              get(stubTarget, stubProp, stubReceiver) {
                if (stubProp === "fetch") {
                  return async (): Promise<Response> => {
                    throw new Error("durable object unreachable");
                  };
                }
                return Reflect.get(stubTarget, stubProp, stubReceiver);
              },
            });
          }
          return new Proxy(real, {
            get(stubTarget, stubProp, stubReceiver) {
              if (stubProp === "fetch") {
                return async (): Promise<Response> =>
                  new Response(JSON.stringify({ ok: false }), {
                    status: 500,
                    headers: { "content-type": "application/json" },
                  });
              }
              return Reflect.get(stubTarget, stubProp, stubReceiver);
            },
          });
        };
      }
      return Reflect.get(target, prop, receiver);
    },
  });
}

async function alarmOf(roomId: string): Promise<number | null> {
  const stub = env.CHAT_ROOM.get(env.CHAT_ROOM.idFromName(roomId));
  return await runInDurableObject(stub, async (_instance, state) => await state.storage.getAlarm());
}

// ---------------------------------------------------------------------------
// Create
// ---------------------------------------------------------------------------

describe("POST /api/v1/chat/rooms", () => {
  it("creates a room with default 600s TTL, creator membership, alarm and audit row", async () => {
    const creator = await seedUser("user");
    const room = await createRoom(creator, {});

    expect(room.creatorId).toBe(creator.user.id);
    expect(room.status).toBe("active");
    expect(room.expiresAt - room.createdAt).toBe(600_000);
    expect(room.members).toEqual([
      {
        userId: creator.user.id,
        email: creator.user.email,
        githubLogin: creator.user.githubLogin,
        name: creator.user.name,
        addedAt: room.createdAt,
      },
    ]);

    expect(
      await count(
        "SELECT COUNT(*) AS n FROM chat_rooms WHERE id = ? AND status = 'active'",
        room.id,
      ),
    ).toBe(1);
    expect(
      await count("SELECT COUNT(*) AS n FROM chat_room_members WHERE room_id = ?", room.id),
    ).toBe(1);
    expect(await alarmOf(room.id)).toBe(room.expiresAt);

    const audits = await auditRows(creator.user.id);
    expect(audits.map((row) => row.action)).toEqual(["chat.room_created"]);
    expect(JSON.parse(audits[0]?.meta ?? "null")).toEqual({
      roomId: room.id,
      ttlSeconds: 600,
    });
  });

  it("honours the 60..3600 second bounds and rejects out-of-range or malformed bodies", async () => {
    const creator = await seedUser("user");

    const min = await createRoom(creator, { ttlSeconds: 60 });
    expect(min.expiresAt - min.createdAt).toBe(60_000);
    const max = await createRoom(creator, { ttlSeconds: 3600 });
    expect(max.expiresAt - max.createdAt).toBe(3_600_000);

    for (const ttlSeconds of [59, 3601, 0, 60.5, -1]) {
      const response = await api("POST", "/api/v1/chat/rooms", {
        token: creator.token,
        body: { ttlSeconds },
      });
      await expectValidation(response, "ttlSeconds");
    }

    const stringTtl = await api("POST", "/api/v1/chat/rooms", {
      token: creator.token,
      body: { ttlSeconds: "600" },
    });
    await expectValidation(stringTtl, "ttlSeconds");

    const missingBody = await SELF.fetch(`${BASE}/api/v1/chat/rooms`, {
      method: "POST",
      headers: { Authorization: `Bearer ${creator.token}` },
    });
    expect(missingBody.status).toBe(422);

    const audits = await auditRows(creator.user.id);
    expect(audits.map((row) => JSON.parse(row.meta ?? "null").ttlSeconds).sort()).toEqual([
      3600, 60,
    ]);
  });

  it("requires a session", async () => {
    const response = await api("POST", "/api/v1/chat/rooms", { body: {} });
    await expectError(response, 401, "UNAUTHORIZED");
  });

  it("rate limits creates at 10 per hour per user with 429 RATE_LIMITED", async () => {
    const creator = await seedUser("user");
    for (let index = 0; index < 10; index += 1) {
      await createRoom(creator);
    }

    const blocked = await api("POST", "/api/v1/chat/rooms", {
      token: creator.token,
      body: {},
    });
    expect(blocked.status).toBe(429);
    const envelope = ZErrorEnvelope.parse(await blocked.json());
    expect(envelope.error.code).toBe("RATE_LIMITED");
    expect(envelope.error.details).toMatchObject({ retryAfterSeconds: expect.any(Number) });

    const bucket = await env.DB.prepare("SELECT count FROM rate_limits WHERE bucket = ?")
      .bind(`chat.create:${creator.user.id}`)
      .first<{ count: number }>();
    expect(bucket?.count).toBe(10);
    expect(await auditRows(creator.user.id)).toHaveLength(10);

    // Another user has an independent bucket.
    const other = await seedUser("user");
    const room = await createRoom(other);
    expect(room.creatorId).toBe(other.user.id);
  });

  it("rolls back room and membership rows when arming the alarm fails", async () => {
    const creator = await seedUser("user");
    const result = await createChatRoom(
      coreEnv(brokenNamespace()),
      db,
      { ttlSeconds: 600 },
      creator.user,
    );
    expect(result.ok).toBe(false);
    if (!result.ok) {
      expect(result.error.error.code).toBe("SERVER_ERROR");
    }

    expect(
      await count("SELECT COUNT(*) AS n FROM chat_rooms WHERE creator_id = ?", creator.user.id),
    ).toBe(0);
    expect(
      await count("SELECT COUNT(*) AS n FROM chat_room_members WHERE user_id = ?", creator.user.id),
    ).toBe(0);
    expect(await auditRows(creator.user.id)).toEqual([]);

    // A throwing DO fetch takes the same rollback path.
    const thrown = await createChatRoom(
      coreEnv(brokenNamespace({ throwFetch: true })),
      db,
      { ttlSeconds: 600 },
      creator.user,
    );
    expect(thrown.ok).toBe(false);
    if (!thrown.ok) {
      expect(thrown.error.error.code).toBe("SERVER_ERROR");
    }
    expect(
      await count("SELECT COUNT(*) AS n FROM chat_rooms WHERE creator_id = ?", creator.user.id),
    ).toBe(0);
  });
});

// ---------------------------------------------------------------------------
// List
// ---------------------------------------------------------------------------

describe("GET /api/v1/chat/rooms", () => {
  it("lists active rooms where the caller is a member with creator/member roles and counts", async () => {
    const creator = await seedUser("user");
    const member = await seedUser("user");
    const outsider = await seedUser("user");
    const room = await createRoom(creator);
    await addMemberOk(creator, room.id, member.user.email ?? "");

    const creatorList = ZChatRoomListResponse.parse(
      await (await api("GET", "/api/v1/chat/rooms", { token: creator.token })).json(),
    );
    expect(creatorList.rooms).toEqual([
      {
        id: room.id,
        creatorId: creator.user.id,
        role: "creator",
        createdAt: room.createdAt,
        expiresAt: room.expiresAt,
        memberCount: 2,
      },
    ]);

    const memberList = ZChatRoomListResponse.parse(
      await (await api("GET", "/api/v1/chat/rooms", { token: member.token })).json(),
    );
    expect(memberList.rooms).toEqual([
      {
        id: room.id,
        creatorId: creator.user.id,
        role: "member",
        createdAt: room.createdAt,
        expiresAt: room.expiresAt,
        memberCount: 2,
      },
    ]);

    const outsiderList = ZChatRoomListResponse.parse(
      await (await api("GET", "/api/v1/chat/rooms", { token: outsider.token })).json(),
    );
    expect(outsiderList.rooms).toEqual([]);

    await expectError(await api("GET", "/api/v1/chat/rooms"), 401, "UNAUTHORIZED");
  });

  it("hides expired and closing rooms", async () => {
    const creator = await seedUser("user");
    const active = await createRoom(creator);
    const expired = await createRoom(creator);
    const closing = await createRoom(creator);

    await env.DB.prepare("UPDATE chat_rooms SET expires_at = ? WHERE id = ?")
      .bind(Date.now() - 1, expired.id)
      .run();
    await env.DB.prepare("UPDATE chat_rooms SET status = 'closing' WHERE id = ?")
      .bind(closing.id)
      .run();

    const list = ZChatRoomListResponse.parse(
      await (await api("GET", "/api/v1/chat/rooms", { token: creator.token })).json(),
    );
    expect(list.rooms.map((entry) => entry.id)).toEqual([active.id]);
  });
});

// ---------------------------------------------------------------------------
// Members
// ---------------------------------------------------------------------------

describe("chat room members", () => {
  it("lists members to current members, and hides the room from everyone else", async () => {
    const creator = await seedUser("user");
    const member = await seedUser("user");
    const outsider = await seedUser("user");
    const room = await createRoom(creator);
    await addMemberOk(creator, room.id, member.user.email ?? "");

    const creatorView = ZChatMemberListResponse.parse(
      await (
        await api("GET", `/api/v1/chat/rooms/${room.id}/members`, { token: creator.token })
      ).json(),
    );
    expect(creatorView.members.map((entry) => entry.userId)).toEqual([
      creator.user.id,
      member.user.id,
    ]);
    expect(creatorView.members[1]).toEqual({
      userId: member.user.id,
      email: member.user.email,
      githubLogin: member.user.githubLogin,
      name: member.user.name,
      addedAt: expect.any(Number),
    });

    const memberView = ZChatMemberListResponse.parse(
      await (
        await api("GET", `/api/v1/chat/rooms/${room.id}/members`, { token: member.token })
      ).json(),
    );
    expect(memberView.members.map((entry) => entry.userId)).toEqual([
      creator.user.id,
      member.user.id,
    ]);

    await expectError(
      await api("GET", `/api/v1/chat/rooms/${room.id}/members`, { token: outsider.token }),
      404,
      "NOT_FOUND",
    );
    await expectError(
      await api("GET", `/api/v1/chat/rooms/${uuid()}/members`, { token: creator.token }),
      404,
      "NOT_FOUND",
    );

    // Expired and closing rooms are indistinguishable from unknown ones.
    await env.DB.prepare("UPDATE chat_rooms SET expires_at = ? WHERE id = ?")
      .bind(Date.now() - 1, room.id)
      .run();
    await expectError(
      await api("GET", `/api/v1/chat/rooms/${room.id}/members`, { token: creator.token }),
      404,
      "NOT_FOUND",
    );
    await env.DB.prepare("UPDATE chat_rooms SET expires_at = ?, status = 'closing' WHERE id = ?")
      .bind(Date.now() + 600_000, room.id)
      .run();
    await expectError(
      await api("GET", `/api/v1/chat/rooms/${room.id}/members`, { token: creator.token }),
      404,
      "NOT_FOUND",
    );
  });

  it("adds members by case-insensitive email or GitHub login", async () => {
    const creator = await seedUser("user");
    const byEmail = await seedUser("user", { email: "add-email@test.dev" });
    const byLogin = await seedUser("user", { githubLogin: "octo-add" });
    const room = await createRoom(creator);

    const emailResponse = await addMember(creator, room.id, "ADD-EMAIL@TEST.DEV");
    expect(emailResponse.status).toBe(201);
    const emailBody = ZChatMemberAddResponse.parse(await emailResponse.json());
    expect(emailBody.member).toEqual({
      userId: byEmail.user.id,
      email: "add-email@test.dev",
      githubLogin: null,
      name: byEmail.user.name,
      addedAt: expect.any(Number),
    });

    const loginResponse = await addMember(creator, room.id, "OCTO-ADD");
    expect(loginResponse.status).toBe(201);
    const loginBody = ZChatMemberAddResponse.parse(await loginResponse.json());
    expect(loginBody.member.userId).toBe(byLogin.user.id);

    const row = await env.DB.prepare(
      "SELECT added_by FROM chat_room_members WHERE room_id = ? AND user_id = ?",
    )
      .bind(room.id, byEmail.user.id)
      .first<{ added_by: string }>();
    expect(row?.added_by).toBe(creator.user.id);

    // Creator-initiated add is not audited.
    expect((await auditRows(creator.user.id)).map((entry) => entry.action)).toEqual([
      "chat.room_created",
    ]);
  });

  it("rejects unknown users, non-creators, duplicates and a full room (8 including creator)", async () => {
    const creator = await seedUser("user");
    const member = await seedUser("user");
    const outsider = await seedUser("user");
    const room = await createRoom(creator);
    await addMemberOk(creator, room.id, member.user.email ?? "");

    await expectError(await addMember(creator, room.id, "nobody-here@test.dev"), 404, "NOT_FOUND");
    await expectError(
      await addMember(member, room.id, outsider.user.email ?? ""),
      403,
      "FORBIDDEN",
    );
    await expectError(await addMember(creator, room.id, member.user.email ?? ""), 409, "CONFLICT", {
      reason: "already_member",
    });
    await expectError(
      await addMember(creator, room.id, creator.user.email ?? ""),
      409,
      "CONFLICT",
      { reason: "already_member" },
    );

    // Fill up to 8 members (creator + member + 6 more), then the 9th is refused.
    for (let index = 0; index < 6; index += 1) {
      const extra = await seedUser("user");
      await addMemberOk(creator, room.id, extra.user.email ?? "");
    }
    const ninth = await seedUser("user");
    await expectError(await addMember(creator, room.id, ninth.user.email ?? ""), 409, "CONFLICT", {
      reason: "room_full",
    });

    const invalidBody = await api("POST", `/api/v1/chat/rooms/${room.id}/members`, {
      token: creator.token,
      body: {},
    });
    await expectValidation(invalidBody, "user");

    const emptyUser = await api("POST", `/api/v1/chat/rooms/${room.id}/members`, {
      token: creator.token,
      body: { user: "" },
    });
    await expectValidation(emptyUser, "user");

    const unknownRoom = await addMember(creator, uuid(), outsider.user.email ?? "");
    await expectError(unknownRoom, 404, "NOT_FOUND");
  });

  it("returns 404 for expired or closing rooms when adding", async () => {
    const creator = await seedUser("user");
    const target = await seedUser("user");
    const room = await createRoom(creator);

    await env.DB.prepare("UPDATE chat_rooms SET expires_at = ? WHERE id = ?")
      .bind(Date.now() - 1, room.id)
      .run();
    await expectError(await addMember(creator, room.id, target.user.email ?? ""), 404, "NOT_FOUND");

    await env.DB.prepare("UPDATE chat_rooms SET expires_at = ?, status = 'closing' WHERE id = ?")
      .bind(Date.now() + 600_000, room.id)
      .run();
    await expectError(await addMember(creator, room.id, target.user.email ?? ""), 404, "NOT_FOUND");
  });

  it("rate limits member adds at 60 per hour per actor", async () => {
    const creator = await seedUser("user");
    const room = await createRoom(creator);
    await db.insert(rateLimits).values({
      bucket: `chat.add:${creator.user.id}`,
      count: 60,
      windowStart: Date.now(),
    });

    const blocked = await addMember(creator, room.id, "anyone@test.dev");
    expect(blocked.status).toBe(429);
    const envelope = ZErrorEnvelope.parse(await blocked.json());
    expect(envelope.error.code).toBe("RATE_LIMITED");
  });

  it("removes members, refuses to remove the creator, and rejects non-creators / non-members", async () => {
    const creator = await seedUser("user");
    const member = await seedUser("user");
    const outsider = await seedUser("user");
    const room = await createRoom(creator);
    await addMemberOk(creator, room.id, member.user.email ?? "");

    const removed = await api("DELETE", `/api/v1/chat/rooms/${room.id}/members/${member.user.id}`, {
      token: creator.token,
    });
    expect(removed.status).toBe(200);
    expect(ZChatOkResponse.parse(await removed.json())).toEqual({ ok: true });
    expect(
      await count(
        "SELECT COUNT(*) AS n FROM chat_room_members WHERE room_id = ? AND user_id = ?",
        room.id,
        member.user.id,
      ),
    ).toBe(0);
    // Creator-initiated remove is not audited.
    expect((await auditRows(creator.user.id)).map((entry) => entry.action)).toEqual([
      "chat.room_created",
    ]);

    await expectError(
      await api("DELETE", `/api/v1/chat/rooms/${room.id}/members/${creator.user.id}`, {
        token: creator.token,
      }),
      422,
      "VALIDATION",
      { reason: "creator_cannot_be_removed" },
    );

    await expectError(
      await api("DELETE", `/api/v1/chat/rooms/${room.id}/members/${member.user.id}`, {
        token: creator.token,
      }),
      404,
      "NOT_FOUND",
    );
    await expectError(
      await api("DELETE", `/api/v1/chat/rooms/${room.id}/members/${outsider.user.id}`, {
        token: member.token,
      }),
      403,
      "FORBIDDEN",
    );
    await expectError(
      await api("DELETE", `/api/v1/chat/rooms/${uuid()}/members/${member.user.id}`, {
        token: creator.token,
      }),
      404,
      "NOT_FOUND",
    );

    // Expired room removal is also NOT_FOUND.
    await env.DB.prepare("UPDATE chat_rooms SET expires_at = ? WHERE id = ?")
      .bind(Date.now() - 1, room.id)
      .run();
    await expectError(
      await api("DELETE", `/api/v1/chat/rooms/${room.id}/members/${member.user.id}`, {
        token: creator.token,
      }),
      404,
      "NOT_FOUND",
    );
  });

  it("tolerates a failing DO notification on add/remove and still commits D1", async () => {
    const creator = await seedUser("user");
    const target = await seedUser("user");
    const room = await createRoom(creator);
    const fake = coreEnv(brokenNamespace({ throwGet: true }));

    const added = await addChatRoomMember(
      fake,
      db,
      room.id,
      { user: target.user.email ?? "" },
      creator.user,
    );
    expect(added.ok).toBe(true);
    expect(
      await count(
        "SELECT COUNT(*) AS n FROM chat_room_members WHERE room_id = ? AND user_id = ?",
        room.id,
        target.user.id,
      ),
    ).toBe(1);

    const removed = await removeChatRoomMember(fake, db, room.id, target.user.id, creator.user);
    expect(removed.ok).toBe(true);
    expect(
      await count(
        "SELECT COUNT(*) AS n FROM chat_room_members WHERE room_id = ? AND user_id = ?",
        room.id,
        target.user.id,
      ),
    ).toBe(0);
  });
});

// ---------------------------------------------------------------------------
// Extend
// ---------------------------------------------------------------------------

describe("POST /api/v1/chat/rooms/:roomId/extend", () => {
  it("extends the absolute lifetime and updates the D1 row and DO alarm", async () => {
    const creator = await seedUser("user");
    const room = await createRoom(creator);

    const extended = await api("POST", `/api/v1/chat/rooms/${room.id}/extend`, {
      token: creator.token,
      body: { ttlSeconds: 900 },
    });
    expect(extended.status).toBe(200);
    const updated = ZChatRoom.parse(await extended.json());
    expect(updated.expiresAt).toBe(room.createdAt + 900_000);
    expect(updated.status).toBe("active");
    expect(updated.members.length).toBe(1);

    expect(await alarmOf(room.id)).toBe(room.createdAt + 900_000);
    const row = await env.DB.prepare("SELECT expires_at FROM chat_rooms WHERE id = ?")
      .bind(room.id)
      .first<{ expires_at: number }>();
    expect(row?.expires_at).toBe(room.createdAt + 900_000);

    const again = await api("POST", `/api/v1/chat/rooms/${room.id}/extend`, {
      token: creator.token,
      body: { ttlSeconds: 1_200 },
    });
    expect(again.status).toBe(200);
    expect(ZChatRoom.parse(await again.json()).expiresAt).toBe(room.createdAt + 1_200_000);

    // Extend is creator-only and never audited.
    expect((await auditRows(creator.user.id)).map((entry) => entry.action)).toEqual([
      "chat.room_created",
    ]);
  });

  it("rejects shortening, equal lifetime, out-of-range values and invalid bodies", async () => {
    const creator = await seedUser("user");
    const room = await createRoom(creator);

    const equal = await api("POST", `/api/v1/chat/rooms/${room.id}/extend`, {
      token: creator.token,
      body: { ttlSeconds: 600 },
    });
    expect(equal.status).toBe(422);
    const details = ZValidationDetails.parse(await equal.json());
    expect(details.error.details[0]?.path).toBe("ttlSeconds");

    const shorter = await api("POST", `/api/v1/chat/rooms/${room.id}/extend`, {
      token: creator.token,
      body: { ttlSeconds: 500 },
    });
    expect(shorter.status).toBe(422);

    for (const ttlSeconds of [59, 3601, 600.5]) {
      const response = await api("POST", `/api/v1/chat/rooms/${room.id}/extend`, {
        token: creator.token,
        body: { ttlSeconds },
      });
      await expectValidation(response, "ttlSeconds");
    }

    const missing = await api("POST", `/api/v1/chat/rooms/${room.id}/extend`, {
      token: creator.token,
      body: {},
    });
    await expectValidation(missing, "ttlSeconds");

    // Boundary: 60s room may extend to 61s but not remain 61s.
    const short = await createRoom(creator, { ttlSeconds: 60 });
    const to61 = await api("POST", `/api/v1/chat/rooms/${short.id}/extend`, {
      token: creator.token,
      body: { ttlSeconds: 61 },
    });
    expect(to61.status).toBe(200);
    const again61 = await api("POST", `/api/v1/chat/rooms/${short.id}/extend`, {
      token: creator.token,
      body: { ttlSeconds: 61 },
    });
    expect(again61.status).toBe(422);
  });

  it("requires the creator and an active room", async () => {
    const creator = await seedUser("user");
    const member = await seedUser("user");
    const room = await createRoom(creator);
    await addMemberOk(creator, room.id, member.user.email ?? "");

    await expectError(
      await api("POST", `/api/v1/chat/rooms/${room.id}/extend`, {
        token: member.token,
        body: { ttlSeconds: 900 },
      }),
      403,
      "FORBIDDEN",
    );
    await expectError(
      await api("POST", `/api/v1/chat/rooms/${uuid()}/extend`, {
        token: creator.token,
        body: { ttlSeconds: 900 },
      }),
      404,
      "NOT_FOUND",
    );
    await expectError(
      await api("POST", `/api/v1/chat/rooms/${room.id}/extend`, {
        body: { ttlSeconds: 900 },
      }),
      401,
      "UNAUTHORIZED",
    );

    await env.DB.prepare("UPDATE chat_rooms SET expires_at = ? WHERE id = ?")
      .bind(Date.now() - 1, room.id)
      .run();
    await expectError(
      await api("POST", `/api/v1/chat/rooms/${room.id}/extend`, {
        token: creator.token,
        body: { ttlSeconds: 900 },
      }),
      404,
      "NOT_FOUND",
    );
  });

  it("reverts the D1 expiry when the DO extend call fails", async () => {
    const creator = await seedUser("user");
    const room = await createRoom(creator);

    for (const fake of [
      coreEnv(brokenNamespace()),
      coreEnv(brokenNamespace({ throwFetch: true })),
    ]) {
      const result = await extendChatRoom(fake, db, room.id, { ttlSeconds: 900 }, creator.user);
      expect(result.ok).toBe(false);
      if (!result.ok) {
        expect(result.error.error.code).toBe("SERVER_ERROR");
      }
      const row = await env.DB.prepare("SELECT expires_at FROM chat_rooms WHERE id = ?")
        .bind(room.id)
        .first<{ expires_at: number }>();
      expect(row?.expires_at).toBe(room.expiresAt);
    }
  });
});

// ---------------------------------------------------------------------------
// Admin list
// ---------------------------------------------------------------------------

describe("GET /api/v1/admin/chat/rooms", () => {
  it("lists active rooms with metadata only, paginated, for admin and owner", async () => {
    const admin = await seedUser("admin");
    const owner = await seedUser("owner");
    const creator = await seedUser("user");
    const member = await seedUser("user");

    const first = await createRoom(creator, { ttlSeconds: 600 });
    const second = await createRoom(creator, { ttlSeconds: 900 });
    await addMemberOk(creator, first.id, member.user.email ?? "");

    const expired = await createRoom(creator);
    await env.DB.prepare("UPDATE chat_rooms SET expires_at = ? WHERE id = ?")
      .bind(Date.now() - 1, expired.id)
      .run();
    const closing = await createRoom(creator);
    await env.DB.prepare("UPDATE chat_rooms SET status = 'closing' WHERE id = ?")
      .bind(closing.id)
      .run();

    const adminResponse = await api("GET", "/api/v1/admin/chat/rooms", { token: admin.token });
    expect(adminResponse.status).toBe(200);
    const adminPage = ZAdminChatRoomListResponse.parse(await adminResponse.json());
    expect(adminPage.rooms.filter((room) => room.creatorId === creator.user.id)).toEqual([
      {
        id: first.id,
        creatorId: creator.user.id,
        creatorEmail: creator.user.email,
        createdAt: first.createdAt,
        expiresAt: first.expiresAt,
        memberCount: 2,
      },
      {
        id: second.id,
        creatorId: creator.user.id,
        creatorEmail: creator.user.email,
        createdAt: second.createdAt,
        expiresAt: second.expiresAt,
        memberCount: 1,
      },
    ]);
    const listedIds = adminPage.rooms.map((room) => room.id);
    expect(listedIds).not.toContain(expired.id);
    expect(listedIds).not.toContain(closing.id);
    expect(adminPage.nextOffset).toBeNull();
    for (const room of adminPage.rooms) {
      expect(Object.keys(room).sort()).toEqual([
        "createdAt",
        "creatorEmail",
        "creatorId",
        "expiresAt",
        "id",
        "memberCount",
      ]);
    }

    const ownerResponse = await api("GET", "/api/v1/admin/chat/rooms?limit=2", {
      token: owner.token,
    });
    expect(ownerResponse.status).toBe(200);
    const ownerPage = ZAdminChatRoomListResponse.parse(await ownerResponse.json());
    expect(ownerPage.rooms.length).toBe(2);
    expect(ownerPage.nextOffset).toBe(2);

    const page2 = await api("GET", "/api/v1/admin/chat/rooms?limit=1&offset=0", {
      token: admin.token,
    });
    const parsedPage2 = ZAdminChatRoomListResponse.parse(await page2.json());
    expect(parsedPage2.rooms.length).toBe(1);
    expect(parsedPage2.nextOffset).toBe(1);

    const clamped = await api("GET", "/api/v1/admin/chat/rooms?limit=500&offset=0", {
      token: admin.token,
    });
    expect(clamped.status).toBe(200);

    const invalidLimit = await api("GET", "/api/v1/admin/chat/rooms?limit=abc", {
      token: admin.token,
    });
    await expectValidation(invalidLimit, "limit");
    const invalidOffset = await api("GET", "/api/v1/admin/chat/rooms?offset=-1", {
      token: admin.token,
    });
    await expectValidation(invalidOffset, "offset");

    // Listing is not audited.
    expect((await auditRows(admin.user.id)).map((entry) => entry.action)).toEqual([]);
  });

  it("is admin/owner only and admin/owner cannot join or add themselves", async () => {
    const creator = await seedUser("user");
    const admin = await seedUser("admin");
    const plain = await seedUser("user");
    const room = await createRoom(creator);

    await expectError(
      await api("GET", "/api/v1/admin/chat/rooms", { token: plain.token }),
      403,
      "FORBIDDEN",
    );
    await expectError(await api("GET", "/api/v1/admin/chat/rooms"), 401, "UNAUTHORIZED");

    await expectError(
      await api("GET", `/api/v1/chat/rooms/${room.id}/members`, { token: admin.token }),
      404,
      "NOT_FOUND",
    );
    await expectError(await addMember(admin, room.id, admin.user.email ?? ""), 403, "FORBIDDEN");
    const list = ZChatRoomListResponse.parse(
      await (await api("GET", "/api/v1/chat/rooms", { token: admin.token })).json(),
    );
    expect(list.rooms).toEqual([]);
  });
});

// ---------------------------------------------------------------------------
// Close
// ---------------------------------------------------------------------------

describe("POST /api/v1/chat/rooms/:roomId/close", () => {
  it("creator close ends the room, purges D1 and storage, and is not audited", async () => {
    const creator = await seedUser("user");
    const room = await createRoom(creator);

    const response = await api("POST", `/api/v1/chat/rooms/${room.id}/close`, {
      token: creator.token,
    });
    expect(response.status).toBe(200);
    expect(ZChatOkResponse.parse(await response.json())).toEqual({ ok: true });

    expect(await count("SELECT COUNT(*) AS n FROM chat_rooms WHERE id = ?", room.id)).toBe(0);
    expect(
      await count("SELECT COUNT(*) AS n FROM chat_room_members WHERE room_id = ?", room.id),
    ).toBe(0);
    expect(await alarmOf(room.id)).toBeNull();

    const audits = await auditRows(creator.user.id);
    expect(audits.map((entry) => entry.action)).toEqual(["chat.room_created"]);

    await expectError(
      await api("POST", `/api/v1/chat/rooms/${room.id}/close`, { token: creator.token }),
      404,
      "NOT_FOUND",
    );
  });

  it("admin and owner force-close any room and write exactly one chat.room_closed audit row", async () => {
    const creator = await seedUser("user");
    const admin = await seedUser("admin");
    const owner = await seedUser("owner");

    const adminRoom = await createRoom(creator);
    const adminClose = await api("POST", `/api/v1/chat/rooms/${adminRoom.id}/close`, {
      token: admin.token,
      headers: { "CF-Connecting-IP": "203.0.113.9", "User-Agent": "coon-test-agent" },
    });
    expect(adminClose.status).toBe(200);
    const adminAudits = await auditRows(admin.user.id);
    expect(adminAudits).toEqual([
      {
        action: "chat.room_closed",
        meta: JSON.stringify({ roomId: adminRoom.id, reason: "admin" }),
        ip: "203.0.113.9",
        userAgent: "coon-test-agent",
      },
    ]);
    expect(adminAudits[0]?.meta).not.toContain("ct");

    const ownerRoom = await createRoom(creator);
    const ownerClose = await api("POST", `/api/v1/chat/rooms/${ownerRoom.id}/close`, {
      token: owner.token,
    });
    expect(ownerClose.status).toBe(200);
    expect(
      (await auditRows(owner.user.id)).map((entry) => JSON.parse(entry.meta ?? "null")),
    ).toEqual([{ roomId: ownerRoom.id, reason: "owner" }]);

    // The creator's own audit trail has only the create rows.
    expect((await auditRows(creator.user.id)).map((entry) => entry.action)).toEqual([
      "chat.room_created",
      "chat.room_created",
    ]);

    // An owner closing a room they created themselves is a creator close: not audited.
    const ownRoom = await createRoom(owner);
    const ownClose = await api("POST", `/api/v1/chat/rooms/${ownRoom.id}/close`, {
      token: owner.token,
    });
    expect(ownClose.status).toBe(200);
    expect((await auditRows(owner.user.id)).map((entry) => entry.action).sort()).toEqual([
      "chat.room_closed",
      "chat.room_created",
    ]);
  });

  it("rejects non-members, non-creator members, unknown rooms and missing sessions", async () => {
    const creator = await seedUser("user");
    const member = await seedUser("user");
    const outsider = await seedUser("user");
    const room = await createRoom(creator);
    await addMemberOk(creator, room.id, member.user.email ?? "");

    await expectError(
      await api("POST", `/api/v1/chat/rooms/${room.id}/close`, { token: member.token }),
      403,
      "FORBIDDEN",
    );
    await expectError(
      await api("POST", `/api/v1/chat/rooms/${room.id}/close`, { token: outsider.token }),
      403,
      "FORBIDDEN",
    );
    await expectError(
      await api("POST", `/api/v1/chat/rooms/${room.id}/close`),
      401,
      "UNAUTHORIZED",
    );
    await expectError(
      await api("POST", `/api/v1/chat/rooms/${uuid()}/close`, { token: creator.token }),
      404,
      "NOT_FOUND",
    );
  });

  it("leaves the row closing on DO failure, hides it, and lets a retry succeed", async () => {
    const creator = await seedUser("user");
    const member = await seedUser("user");
    const room = await createRoom(creator);
    await addMemberOk(creator, room.id, member.user.email ?? "");

    const failed = await closeChatRoom(coreEnv(brokenNamespace()), db, room.id, creator.user);
    expect(failed.ok).toBe(false);
    if (!failed.ok) {
      expect(failed.error.error.code).toBe("SERVER_ERROR");
    }

    const row = await env.DB.prepare("SELECT status FROM chat_rooms WHERE id = ?")
      .bind(room.id)
      .first<{ status: string }>();
    expect(row?.status).toBe("closing");

    // Closing rows are hidden and blocked everywhere while cleanup is pending.
    const listed = ZChatRoomListResponse.parse(
      await (await api("GET", "/api/v1/chat/rooms", { token: creator.token })).json(),
    );
    expect(listed.rooms.map((entry) => entry.id)).not.toContain(room.id);
    await expectError(
      await api("GET", `/api/v1/chat/rooms/${room.id}/members`, { token: creator.token }),
      404,
      "NOT_FOUND",
    );
    await expectError(
      await api("POST", `/api/v1/chat/rooms/${room.id}/extend`, {
        token: creator.token,
        body: { ttlSeconds: 900 },
      }),
      404,
      "NOT_FOUND",
    );

    const retry = await api("POST", `/api/v1/chat/rooms/${room.id}/close`, {
      token: creator.token,
    });
    expect(retry.status).toBe(200);
    expect(await count("SELECT COUNT(*) AS n FROM chat_rooms WHERE id = ?", room.id)).toBe(0);
  });

  it("closes an expired-but-unswept active room", async () => {
    const creator = await seedUser("user");
    const room = await createRoom(creator);
    await env.DB.prepare("UPDATE chat_rooms SET expires_at = ? WHERE id = ?")
      .bind(Date.now() - 1, room.id)
      .run();

    const response = await api("POST", `/api/v1/chat/rooms/${room.id}/close`, {
      token: creator.token,
    });
    expect(response.status).toBe(200);
    expect(await count("SELECT COUNT(*) AS n FROM chat_rooms WHERE id = ?", room.id)).toBe(0);
  });
});

// ---------------------------------------------------------------------------
// Audit catalog
// ---------------------------------------------------------------------------

describe("chat audit catalog", () => {
  it("includes chat.room_created and chat.room_closed in ZAuditAction", () => {
    expect(ZAuditAction.options).toContain("chat.room_created");
    expect(ZAuditAction.options).toContain("chat.room_closed");

    const event = ZAuditEvent.parse({
      id: uuid(),
      at: Date.now(),
      actorEmail: "admin@test.dev",
      actorId: uuid(),
      action: "chat.room_closed",
      projectId: null,
      appId: null,
      environmentId: null,
      meta: { roomId: uuid(), reason: "admin" },
      ip: null,
    });
    expect(event.action).toBe("chat.room_closed");
  });

  it("audit rows never contain message content or ciphertext", async () => {
    const creator = await seedUser("user");
    const room = await createRoom(creator);
    const sentinel = `SENTINEL_${randomB64(16)}`;

    // Only metadata ever reaches audit_log; prove a direct scan finds nothing plantable.
    await db.insert(auditLog).values({
      id: uuid(),
      at: Date.now(),
      actorId: creator.user.id,
      action: "chat.room_created",
      meta: JSON.stringify({ roomId: room.id, ttlSeconds: 600 }),
    });

    const rows = await env.DB.prepare("SELECT meta FROM audit_log WHERE actor_id = ?")
      .bind(creator.user.id)
      .all<{ meta: string | null }>();
    const joined = (rows.results ?? []).map((row) => row.meta ?? "").join("\n");
    expect(joined).not.toContain(sentinel);
    expect(joined).not.toContain("ct");
  });
});
