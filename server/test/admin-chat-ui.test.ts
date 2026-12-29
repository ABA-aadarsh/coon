import { applyD1Migrations, env, runInDurableObject } from "cloudflare:test";
import { Hono } from "hono";
import { beforeAll, describe, expect, it } from "vitest";
import { adminUiRouter } from "../src/admin-ui/routes";
import { getClient } from "../src/db/client";
import { chatRooms, serverMeta, users } from "../src/db/schema";
import type { TWorkerEnv } from "../src/env";
import { create as createSession } from "../src/lib/sessions";
import type { HonoAppEnv } from "../src/middleware/auth";
import { addChatRoomMember, createChatRoom } from "../src/routes/chat";
import type { TRole, TUser } from "../src/types";

/**
 * Owner `/admin/chat` page tests (plans/sprint-2 contract): owner-only, no JS,
 * metadata table, two-step close confirm with CSRF, nav + dashboard links,
 * form close through the shared close handler with audit and cleanup.
 */

const BASE = "https://coon.test";

const ENV: TWorkerEnv = {
  COON_SERVER_NAME: "coon",
  COON_OWNER_EMAIL: "owner@test.dev",
  COON_MASTER_KEY: "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=",
  COON_GITHUB_CLIENT_ID: "test-client-id",
  COON_GITHUB_CLIENT_SECRET: "test-secret",
  DB: env.DB,
  CHAT_ROOM: env.CHAT_ROOM,
};

const app = new Hono<HonoAppEnv>();
app.route("/", adminUiRouter());

const db = getClient(env.DB);

const CSRF_INPUT = /name="csrf" value="([0-9a-f]{64})"/;

beforeAll(async () => {
  await applyD1Migrations(env.DB, env.TEST_MIGRATIONS);
  await db.insert(serverMeta).values({
    id: 1,
    serverName: "coon",
    schemaVersion: 2,
    createdAt: Date.now(),
  });
});

async function insertUser(role: TRole, email: string, name: string): Promise<TUser> {
  const at = Date.now();
  const user: TUser = {
    id: crypto.randomUUID(),
    email,
    githubLogin: null,
    name,
    role,
    createdAt: at,
    updatedAt: at,
  };
  await db.insert(users).values({ ...user, githubId: `sub-${user.id.slice(0, 8)}` });
  return user;
}

type TGetOptions = { readonly token?: string };

async function get(path: string, options: TGetOptions = {}): Promise<Response> {
  const headers: Record<string, string> = {};
  if (options.token !== undefined) {
    headers.cookie = `coon_session=${options.token}`;
  }
  return await app.request(`${BASE}${path}`, { method: "GET", headers }, ENV);
}

async function postForm(
  path: string,
  form: Readonly<Record<string, string>>,
  options: TGetOptions = {},
): Promise<Response> {
  const headers: Record<string, string> = {
    "content-type": "application/x-www-form-urlencoded",
  };
  if (options.token !== undefined) {
    headers.cookie = `coon_session=${options.token}`;
  }
  const body = new URLSearchParams();
  for (const [key, value] of Object.entries(form)) {
    body.append(key, value);
  }
  return await app.request(
    `${BASE}${path}`,
    { method: "POST", headers, body: body.toString() },
    ENV,
  );
}

async function scrapeCsrf(path: string, token: string): Promise<string> {
  const response = await get(path, { token });
  expect(response.status).toBe(200);
  const match = CSRF_INPUT.exec(await response.text());
  if (match?.[1] === undefined) {
    throw new Error(`no csrf input on ${path}`);
  }
  return match[1];
}

async function count(sql: string, ...params: unknown[]): Promise<number> {
  const row = await env.DB.prepare(sql)
    .bind(...params)
    .first<{ n: number }>();
  return row?.n ?? 0;
}

type TSeed = {
  readonly owner: TUser;
  readonly admin: TUser;
  readonly creator: TUser;
  readonly member: TUser;
  readonly ownerToken: string;
  readonly adminToken: string;
  readonly creatorToken: string;
};

let seed: TSeed;
let roomId = "";
let memberCountRoomId = "";

beforeAll(async () => {
  const owner = await insertUser("owner", "owner@test.dev", "Owner");
  const admin = await insertUser("admin", "admin@test.dev", "Admin");
  const creator = await insertUser("user", "creator@test.dev", "Creator");
  const member = await insertUser("user", "member@test.dev", "Member");
  seed = {
    owner,
    admin,
    creator,
    member,
    ownerToken: (await createSession(db, owner.id)).token,
    adminToken: (await createSession(db, admin.id)).token,
    creatorToken: (await createSession(db, creator.id)).token,
  };

  const created = await createChatRoom(ENV, db, { ttlSeconds: 600 }, creator);
  if (!created.ok) {
    throw new Error("failed to create room fixture");
  }
  roomId = created.room.id;
  memberCountRoomId = created.room.id;

  // A second room with an added member so the table shows memberCount 2.
  const withMember = await createChatRoom(ENV, db, { ttlSeconds: 600 }, creator);
  if (!withMember.ok) {
    throw new Error("failed to create room fixture 2");
  }
  memberCountRoomId = withMember.room.id;
  const added = await addChatRoomMember(
    ENV,
    db,
    memberCountRoomId,
    { user: member.email ?? "" },
    creator,
  );
  if (!added.ok) {
    throw new Error("failed to add member fixture");
  }

  // Expired and closing rooms must not appear on the page.
  const at = Date.now();
  await db.insert(chatRooms).values([
    {
      id: crypto.randomUUID(),
      creatorId: creator.id,
      status: "active",
      createdAt: at - 700_000,
      expiresAt: at - 1,
    },
    {
      id: crypto.randomUUID(),
      creatorId: creator.id,
      status: "closing",
      createdAt: at,
      expiresAt: at + 600_000,
    },
  ]);
});

describe("/admin/chat page", () => {
  it("is owner-only: redirects without cookie, 403 page for admins", async () => {
    const anonymous = await get("/admin/chat");
    expect(anonymous.status).toBe(302);
    expect(anonymous.headers.get("location")).toBe("/admin/login");

    const adminResponse = await get("/admin/chat", { token: seed.adminToken });
    expect(adminResponse.status).toBe(403);
    expect(await adminResponse.text()).toContain("owner only");
  });

  it("renders active rooms with metadata only, no scripts, and no expired/closing rows", async () => {
    const response = await get("/admin/chat", { token: seed.ownerToken });
    expect(response.status).toBe(200);
    expect(response.headers.get("content-security-policy")).toBe(
      "default-src 'self'; style-src 'unsafe-inline'",
    );
    const body = await response.text();
    expect(body).toContain("Chat rooms");
    expect(body).toContain("coon admin — chat");
    expect(body).toContain(roomId);
    expect(body).toContain(memberCountRoomId);
    expect(body).toContain("creator@test.dev");
    expect(body).toContain(`href="/admin/chat?confirm=${encodeURIComponent(`room:${roomId}`)}"`);
    expect(body).not.toContain(`/admin/chat/${roomId}/close`);
    expect(body).not.toContain("<script");
    expect(body).toContain('href="/admin/chat"');
    // Only the two active fixture rooms are listed; expired/closing rows are absent.
    const activeCount = await count(
      "SELECT COUNT(*) AS n FROM chat_rooms WHERE status = 'active' AND expires_at > ?",
      Date.now(),
    );
    expect(body).toContain(`<td>${activeCount}</td>`);
  });

  it("links to the chat page from the dashboard and every page nav", async () => {
    const dashboard = await get("/admin", { token: seed.ownerToken });
    expect(dashboard.status).toBe(200);
    expect(await dashboard.text()).toContain('href="/admin/chat"');
    const slots = await get("/admin/slots", { token: seed.ownerToken });
    expect(await slots.text()).toContain('href="/admin/chat"');
  });

  it("uses a two-step confirm before rendering the close form", async () => {
    const confirmKey = `room:${roomId}`;
    const confirming = await get(`/admin/chat?confirm=${encodeURIComponent(confirmKey)}`, {
      token: seed.ownerToken,
    });
    expect(confirming.status).toBe(200);
    const body = await confirming.text();
    expect(body).toContain(`action="/admin/chat/${roomId}/close"`);
    expect(body).toContain("yes, close room");
    expect(body).toContain("cancel");
  });

  it("rejects close posts without a valid CSRF token", async () => {
    const missing = await postForm(`/admin/chat/${roomId}/close`, {}, { token: seed.ownerToken });
    expect(missing.status).toBe(403);
    expect(await missing.text()).toContain("invalid or missing csrf token");

    const wrong = await postForm(
      `/admin/chat/${roomId}/close`,
      { csrf: "0".repeat(64) },
      { token: seed.ownerToken },
    );
    expect(wrong.status).toBe(403);
    expect(await count("SELECT COUNT(*) AS n FROM chat_rooms WHERE id = ?", roomId)).toBe(1);
  });

  it("closes a room through the form, audits the owner force-close and purges everything", async () => {
    const csrf = await scrapeCsrf("/admin/chat", seed.ownerToken);
    const before = await count(
      "SELECT COUNT(*) AS n FROM audit_log WHERE action = 'chat.room_closed' AND actor_id = ?",
      seed.owner.id,
    );

    const response = await postForm(
      `/admin/chat/${memberCountRoomId}/close`,
      { csrf },
      { token: seed.ownerToken },
    );
    expect(response.status).toBe(302);
    expect(response.headers.get("location")).toBe("/admin/chat?ok=room_closed");

    expect(
      await count("SELECT COUNT(*) AS n FROM chat_rooms WHERE id = ?", memberCountRoomId),
    ).toBe(0);
    expect(
      await count(
        "SELECT COUNT(*) AS n FROM chat_room_members WHERE room_id = ?",
        memberCountRoomId,
      ),
    ).toBe(0);
    const stub = env.CHAT_ROOM.get(env.CHAT_ROOM.idFromName(memberCountRoomId));
    const alarm = await runInDurableObject(
      stub,
      async (_instance, state) => await state.storage.getAlarm(),
    );
    expect(alarm).toBeNull();

    expect(
      await count(
        "SELECT COUNT(*) AS n FROM audit_log WHERE action = 'chat.room_closed' AND actor_id = ?",
        seed.owner.id,
      ),
    ).toBe(before + 1);
    const auditRow = await env.DB.prepare(
      "SELECT meta FROM audit_log WHERE action = 'chat.room_closed' AND actor_id = ? ORDER BY rowid DESC LIMIT 1",
    )
      .bind(seed.owner.id)
      .first<{ meta: string | null }>();
    expect(JSON.parse(auditRow?.meta ?? "null")).toEqual({
      roomId: memberCountRoomId,
      reason: "owner",
    });

    const flashPage = await get("/admin/chat?ok=room_closed", { token: seed.ownerToken });
    expect(await flashPage.text()).toContain("Room closed.");

    // Closing an already-gone room flashes NOT_FOUND.
    const gone = await postForm(
      `/admin/chat/${memberCountRoomId}/close`,
      { csrf },
      { token: seed.ownerToken },
    );
    expect(gone.status).toBe(302);
    expect(gone.headers.get("location")).toBe("/admin/chat?error=NOT_FOUND");
  });

  it("does not audit an owner closing their own room (creator-initiated close)", async () => {
    const created = await createChatRoom(ENV, db, { ttlSeconds: 600 }, seed.owner);
    if (!created.ok) {
      throw new Error("failed to create owner room");
    }
    const before = await count(
      "SELECT COUNT(*) AS n FROM audit_log WHERE action = 'chat.room_closed' AND actor_id = ?",
      seed.owner.id,
    );
    const csrf = await scrapeCsrf("/admin/chat", seed.ownerToken);
    const response = await postForm(
      `/admin/chat/${created.room.id}/close`,
      { csrf },
      { token: seed.ownerToken },
    );
    expect(response.status).toBe(302);
    expect(response.headers.get("location")).toBe("/admin/chat?ok=room_closed");
    expect(
      await count(
        "SELECT COUNT(*) AS n FROM audit_log WHERE action = 'chat.room_closed' AND actor_id = ?",
        seed.owner.id,
      ),
    ).toBe(before);
    expect(
      await count(
        "SELECT COUNT(*) AS n FROM audit_log WHERE action = 'chat.room_created' AND actor_id = ?",
        seed.owner.id,
      ),
    ).toBe(1);
  });
});
