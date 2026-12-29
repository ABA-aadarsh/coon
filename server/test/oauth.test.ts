import { applyD1Migrations, env } from "cloudflare:test";
import { eq } from "drizzle-orm";
import { Hono } from "hono";
import { afterAll, afterEach, beforeAll, describe, expect, it } from "vitest";
import { z } from "zod";
import { getClient } from "../src/db/client";
import { auditLog, oauthChallenges, sessions, users } from "../src/db/schema";
import type { TWorkerEnv } from "../src/env";
import { genToken, s256Challenge } from "../src/lib/crypto";
import { ZErrorEnvelope } from "../src/lib/errors";
import { exchangeCode, fetchIdentity } from "../src/lib/github";
import type { HonoAppEnv } from "../src/middleware/auth";
import { meRouter } from "../src/routes/me";
import {
  oauthRouter,
  startWebChallenge,
  type TLoginResponse,
  ZLoginResponse,
} from "../src/routes/oauth";
import type { TRole } from "../src/types";
import {
  installGitHubMock,
  type TGitHubMock,
  type TIdentityFixture,
  uninstallGitHubMock,
} from "./github-mock";

/**
 * OAuth + slot + session integration over the real D1 schema and the real
 * route handlers; only GitHub is mocked (plans/12-server-testing.md). The test
 * app mounts the routers exactly as a later wave will mount them on `/`.
 */

const BASE = "https://coon.test";

const CLIENT_ID = "test-client-id";

const LOOPBACK = "http://127.0.0.1:51789/callback";

const WEB_REDIRECT = `${BASE}/api/v1/oauth/web/callback`;

const DAY_MS = 86_400_000;

const ENV: TWorkerEnv = {
  COON_SERVER_NAME: "coon",
  COON_OWNER_EMAIL: "owner@test.dev",
  COON_MASTER_KEY: "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=",
  COON_GITHUB_CLIENT_ID: CLIENT_ID,
  COON_GITHUB_CLIENT_SECRET: "test-secret",
  DB: env.DB,
  CHAT_ROOM: env.CHAT_ROOM,
};

const app = new Hono<HonoAppEnv>();
app.route("/", oauthRouter);
app.route("/", meRouter);

const db = getClient(env.DB);

let mock: TGitHubMock;

/** Each login uses a distinct numeric account id: `github_id` is unique. */
let nextAccountId = 1000;

function accountId(): number {
  nextAccountId += 1;
  return nextAccountId;
}

beforeAll(async () => {
  await applyD1Migrations(env.DB, env.TEST_MIGRATIONS);
  mock = await installGitHubMock();
});

afterEach(() => {
  mock.reset();
});

afterAll(() => {
  uninstallGitHubMock();
});

/** A fresh rate-limit bucket per request unless a test pins the IP. */
function freshIp(): string {
  return `ip-${crypto.randomUUID()}`;
}

async function request(path: string, init: RequestInit = {}): Promise<Response> {
  return await app.request(`${BASE}${path}`, init, ENV);
}

function jsonInit(
  body: unknown,
  options: { readonly ip?: string; readonly headers?: Record<string, string> } = {},
): RequestInit {
  return {
    method: "POST",
    headers: {
      "content-type": "application/json",
      "cf-connecting-ip": options.ip ?? freshIp(),
      "user-agent": "coon-test",
      ...options.headers,
    },
    body: JSON.stringify(body),
  };
}

async function startChallenge(
  ip: string = freshIp(),
): Promise<{ state: string; verifier: string }> {
  const verifier = genToken();
  const state = genToken();
  const response = await request(
    "/api/v1/oauth/start",
    jsonInit(
      { state, codeChallenge: await s256Challenge(verifier), redirectUri: LOOPBACK },
      { ip },
    ),
  );
  expect(response.status).toBe(200);
  return { state, verifier };
}

/** Runs the CLI flow end-to-end for the mock's configured identity. */
async function cliLogin(
  identity: TIdentityFixture,
  ip: string = freshIp(),
): Promise<{ response: Response; state: string; verifier: string }> {
  mock.setIdentity(identity);
  const { state, verifier } = await startChallenge(ip);
  const response = await request(
    "/api/v1/oauth/callback",
    jsonInit({ code: "mock-auth-code", codeVerifier: verifier, state }, { ip }),
  );
  return { response, state, verifier };
}

async function expectError(response: Response, status: number, code: string): Promise<void> {
  expect(response.status).toBe(status);
  const body = ZErrorEnvelope.parse(await response.json());
  expect(body.error.code).toBe(code);
}

type TSeedSlot = {
  readonly id: string;
  readonly email: string | null;
  readonly githubLogin: string | null;
  readonly githubId: string | null;
};

async function seedSlot(input: {
  readonly role?: TRole;
  readonly email?: string | null;
  readonly githubLogin?: string;
  readonly githubId?: string;
  readonly name?: string;
}): Promise<TSeedSlot> {
  const id = crypto.randomUUID();
  const now = Date.now();
  const email = input.email === undefined ? `slot-${id}@test.dev` : input.email;
  await db.insert(users).values({
    id,
    email,
    githubLogin: input.githubLogin ?? null,
    githubId: input.githubId ?? null,
    name: input.name ?? null,
    role: input.role ?? "user",
    createdAt: now,
    updatedAt: now,
  });
  return {
    id,
    email,
    githubLogin: input.githubLogin ?? null,
    githubId: input.githubId ?? null,
  };
}

function emailOf(slot: TSeedSlot): string {
  if (slot.email === null) {
    throw new Error("expected a slot with an email");
  }
  return slot.email;
}

async function slottedUser(id: string): Promise<{
  email: string | null;
  githubLogin: string | null;
  githubId: string | null;
  name: string | null;
}> {
  const [row] = await db
    .select({
      email: users.email,
      githubLogin: users.githubLogin,
      githubId: users.githubId,
      name: users.name,
    })
    .from(users)
    .where(eq(users.id, id))
    .limit(1);
  if (row === undefined) {
    throw new Error("seeded user row disappeared");
  }
  return row;
}

async function sessionCount(userId: string): Promise<number> {
  const rows = await db
    .select({ tokenHash: sessions.tokenHash })
    .from(sessions)
    .where(eq(sessions.userId, userId));
  return rows.length;
}

type TAuditRow = { readonly action: string; readonly meta: string | null };

async function auditRows(actorId: string): Promise<TAuditRow[]> {
  return await db
    .select({ action: auditLog.action, meta: auditLog.meta })
    .from(auditLog)
    .where(eq(auditLog.actorId, actorId));
}

async function challengeExists(state: string): Promise<boolean> {
  const [row] = await db
    .select({ state: oauthChallenges.state })
    .from(oauthChallenges)
    .where(eq(oauthChallenges.state, state))
    .limit(1);
  return row !== undefined;
}

async function meWithToken(token: string): Promise<Response> {
  return await request("/api/v1/me", {
    headers: { Authorization: `Bearer ${token}`, "cf-connecting-ip": freshIp() },
  });
}

function loginBody(raw: unknown): TLoginResponse {
  return ZLoginResponse.parse(raw);
}

function cookieToken(response: Response): string {
  const header = response.headers.get("set-cookie");
  if (header === null) {
    throw new Error("expected a Set-Cookie header");
  }
  const match = /coon_session=([^;]+)/.exec(header);
  if (match?.[1] === undefined) {
    throw new Error("expected a coon_session cookie");
  }
  return match[1];
}

describe("POST /api/v1/oauth/start", () => {
  it("stores the challenge, redirect and a 10 minute TTL, with no verifier", async () => {
    const state = genToken();
    const codeChallenge = await s256Challenge(genToken());
    const before = Date.now();

    const response = await request(
      "/api/v1/oauth/start",
      jsonInit({ state, codeChallenge, redirectUri: LOOPBACK }),
    );
    expect(response.status).toBe(200);
    expect(await response.json()).toEqual({ ok: true });

    const [row] = await db
      .select({
        codeChallenge: oauthChallenges.codeChallenge,
        codeVerifier: oauthChallenges.codeVerifier,
        redirectUri: oauthChallenges.redirectUri,
        expiresAt: oauthChallenges.expiresAt,
      })
      .from(oauthChallenges)
      .where(eq(oauthChallenges.state, state))
      .limit(1);
    expect(row?.codeChallenge).toBe(codeChallenge);
    expect(row?.codeVerifier).toBeNull();
    expect(row?.redirectUri).toBe(LOOPBACK);
    expect(row?.expiresAt).toBeGreaterThanOrEqual(before + 600_000);
  });

  it("rejects a state shorter than 43 chars with 422 VALIDATION", async () => {
    const state = "too-short";

    const response = await request(
      "/api/v1/oauth/start",
      jsonInit({ state, codeChallenge: "x".repeat(43), redirectUri: LOOPBACK }),
    );
    await expectError(response, 422, "VALIDATION");
    expect(await challengeExists(state)).toBe(false);
  });

  it("rejects a redirect that is not a 127.0.0.1 loopback callback", async () => {
    for (const redirectUri of [
      "http://localhost:51789/callback",
      "https://evil.test/callback",
      "http://127.0.0.1:0/callback",
      "http://127.0.0.1:70000/callback",
      "http://127.0.0.1:51789/other",
    ]) {
      const response = await request(
        "/api/v1/oauth/start",
        jsonInit({ state: genToken(), codeChallenge: "x".repeat(43), redirectUri }),
      );
      await expectError(response, 422, "VALIDATION");
    }
  });

  it("rejects a non-JSON body with 422 VALIDATION", async () => {
    const response = await request("/api/v1/oauth/start", {
      method: "POST",
      headers: { "content-type": "application/json", "cf-connecting-ip": freshIp() },
      body: "not json",
    });
    await expectError(response, 422, "VALIDATION");
  });
});

describe("POST /api/v1/oauth/callback (CLI)", () => {
  it("rejects an unslotted account with 403 SLOT_NOT_FOUND and no session", async () => {
    const { response, state } = await cliLogin({
      id: accountId(),
      login: "unslotted",
      email: "unslotted@test.dev",
      name: "Nobody",
    });

    await expectError(response, 403, "SLOT_NOT_FOUND");
    expect(await challengeExists(state)).toBe(false);
  });

  it("binds the github id on first login, audits slot.claimed + login, and mints a working session", async () => {
    const slot = await seedSlot({});
    const email = emailOf(slot);
    const id = accountId();

    const { response, state } = await cliLogin({
      id,
      login: "first-login",
      email,
      name: "First Login",
    });
    expect(response.status).toBe(200);

    const login = loginBody(await response.json());
    expect(login.token).toHaveLength(43);
    expect(login.expiresAt).toBeGreaterThan(Date.now());
    expect(login.user).toMatchObject({
      id: slot.id,
      email,
      githubLogin: "first-login",
      name: "First Login",
      role: "user",
    });

    const persisted = await slottedUser(slot.id);
    expect(persisted.githubId).toBe(String(id));
    expect(persisted.githubLogin).toBe("first-login");
    expect(persisted.name).toBe("First Login");

    const audits = await auditRows(slot.id);
    expect(audits.map((row) => row.action).sort()).toEqual(["login", "slot.claimed"]);
    const claimedRow = audits.find((row) => row.action === "slot.claimed");
    expect(JSON.parse(claimedRow?.meta ?? "{}")).toEqual({ email, login: "first-login" });

    expect(await challengeExists(state)).toBe(false);
    expect(await sessionCount(slot.id)).toBe(1);

    const me = await meWithToken(login.token);
    expect(me.status).toBe(200);
    expect(await me.json()).toMatchObject({ user: { id: slot.id, role: "user" }, scopes: [] });
  });

  it("accepts a claimed slot with the same id and refreshes login + name", async () => {
    const id = accountId();
    const slot = await seedSlot({
      githubId: String(id),
      githubLogin: "old-login",
      name: "Old Name",
    });
    const email = emailOf(slot);

    const { response } = await cliLogin({ id, login: "new-login", email, name: "New Name" });
    expect(response.status).toBe(200);
    loginBody(await response.json());

    const persisted = await slottedUser(slot.id);
    expect(persisted.name).toBe("New Name");
    expect(persisted.githubLogin).toBe("new-login");
    const actions = (await auditRows(slot.id)).map((row) => row.action);
    expect(actions).toEqual(["login"]);
    expect(await sessionCount(slot.id)).toBe(1);
  });

  it("blocks a different github id with 403 ACCOUNT_MISMATCH, audits it, and creates no session", async () => {
    const slot = await seedSlot({ githubId: "9001" });

    const { response, state } = await cliLogin({
      id: accountId(),
      login: "impostor",
      email: emailOf(slot),
      name: "Impostor",
    });

    await expectError(response, 403, "ACCOUNT_MISMATCH");
    expect((await slottedUser(slot.id)).githubId).toBe("9001");
    expect(await sessionCount(slot.id)).toBe(0);
    expect(await challengeExists(state)).toBe(false);

    const mismatch = (await auditRows(slot.id)).find(
      (row) => row.action === "slot.account_mismatch",
    );
    expect(JSON.parse(mismatch?.meta ?? "{}")).toEqual({
      email: emailOf(slot),
      login: "impostor",
    });
  });

  it("claims a login-keyed slot and fills its email from GitHub", async () => {
    const slot = await seedSlot({ email: null, githubLogin: "login-only" });
    const id = accountId();

    const { response } = await cliLogin({
      id,
      login: "login-only",
      email: "filled@test.dev",
      name: "Filled",
    });
    expect(response.status).toBe(200);

    const persisted = await slottedUser(slot.id);
    expect(persisted.email).toBe("filled@test.dev");
    expect(persisted.githubId).toBe(String(id));
  });

  it("claims an email-keyed slot and fills its github login", async () => {
    const slot = await seedSlot({});
    const id = accountId();

    const { response } = await cliLogin({
      id,
      login: "email-keyed",
      email: emailOf(slot),
    });
    expect(response.status).toBe(200);

    const persisted = await slottedUser(slot.id);
    expect(persisted.githubLogin).toBe("email-keyed");
    expect(persisted.githubId).toBe(String(id));
  });

  it("refuses to log in when the login and email point at different slots", async () => {
    const byEmail = await seedSlot({});
    const byLogin = await seedSlot({ email: null, githubLogin: "two-slots" });

    const { response } = await cliLogin({
      id: accountId(),
      login: "two-slots",
      email: emailOf(byEmail),
    });

    await expectError(response, 403, "ACCOUNT_MISMATCH");
    expect(await sessionCount(byEmail.id)).toBe(0);
    expect(await sessionCount(byLogin.id)).toBe(0);
    expect((await slottedUser(byEmail.id)).githubId).toBeNull();
    expect((await slottedUser(byLogin.id)).githubId).toBeNull();
  });

  it("does not steal a GitHub login another slot already holds", async () => {
    const holder = await seedSlot({ email: null, githubLogin: "taken-login" });
    const byEmail = await seedSlot({ githubId: "8001" });

    // The account behind 8001 renamed itself to a login another slot owns.
    const { response } = await cliLogin({
      id: 8001,
      login: "taken-login",
      email: emailOf(byEmail),
    });
    expect(response.status).toBe(200);

    expect((await slottedUser(holder.id)).githubLogin).toBe("taken-login");
    expect((await slottedUser(byEmail.id)).githubLogin).toBeNull();
  });

  it("rejects a reused state with 400 BAD_STATE", async () => {
    const slot = await seedSlot({});
    const identity = {
      id: accountId(),
      login: "reuse",
      email: emailOf(slot),
      name: "Reuse",
    };
    const { state, verifier } = await cliLogin(identity);
    mock.setIdentity(identity);

    const replay = await request(
      "/api/v1/oauth/callback",
      jsonInit({ code: "mock-auth-code", codeVerifier: verifier, state }),
    );
    await expectError(replay, 400, "BAD_STATE");
    expect(await sessionCount(slot.id)).toBe(1);
  });

  it("rejects an expired challenge with 400 BAD_STATE and deletes the row", async () => {
    const state = genToken();
    const verifier = genToken();
    await db.insert(oauthChallenges).values({
      state,
      codeChallenge: await s256Challenge(verifier),
      codeVerifier: null,
      redirectUri: LOOPBACK,
      createdAt: Date.now() - 700_000,
      expiresAt: Date.now() - 1,
    });

    const response = await request(
      "/api/v1/oauth/callback",
      jsonInit({ code: "mock-auth-code", codeVerifier: verifier, state }),
    );
    await expectError(response, 400, "BAD_STATE");
    expect(await challengeExists(state)).toBe(false);
  });

  it("rejects an unknown state with 400 BAD_STATE", async () => {
    const response = await request(
      "/api/v1/oauth/callback",
      jsonInit({ code: "mock-auth-code", codeVerifier: genToken(), state: genToken() }),
    );
    await expectError(response, 400, "BAD_STATE");
  });

  it("maps a failed token exchange to 400 OAUTH_FAILED and creates no session", async () => {
    const slot = await seedSlot({});
    mock.failTokenEndpoint(400);
    const identity = { id: accountId(), login: "bad-code", email: emailOf(slot) };

    const { response } = await cliLogin(identity);
    await expectError(response, 400, "OAUTH_FAILED");
    expect(await sessionCount(slot.id)).toBe(0);
    expect((await slottedUser(slot.id)).githubId).toBeNull();

    // The challenge survives, so a retry with a good exchange still works.
    mock.restoreTokenEndpoint();
    const retry = await cliLogin(identity);
    expect(retry.response.status).toBe(200);
  });

  it("maps a failed /user call to 400 OAUTH_FAILED", async () => {
    const slot = await seedSlot({});
    mock.failUserEndpoint(500);

    const { response } = await cliLogin({
      id: accountId(),
      login: "no-user",
      email: emailOf(slot),
    });
    await expectError(response, 400, "OAUTH_FAILED");
    expect((await slottedUser(slot.id)).githubId).toBeNull();
  });

  it("maps a failed /user/emails call to 400 OAUTH_FAILED", async () => {
    const slot = await seedSlot({});
    mock.failEmailsEndpoint(500);

    const { response } = await cliLogin({
      id: accountId(),
      login: "no-mail",
      email: emailOf(slot),
    });
    await expectError(response, 400, "OAUTH_FAILED");
  });

  it("rejects an unverified primary email with 400 OAUTH_FAILED", async () => {
    const slot = await seedSlot({});

    const { response } = await cliLogin({
      id: accountId(),
      login: "unverified",
      email: emailOf(slot),
      emailVerified: false,
    });
    await expectError(response, 400, "OAUTH_FAILED");
    expect((await slottedUser(slot.id)).githubId).toBeNull();
  });

  it("rejects an account without a primary email with 400 OAUTH_FAILED", async () => {
    const slot = await seedSlot({});

    const { response } = await cliLogin({
      id: accountId(),
      login: "no-primary",
      email: emailOf(slot),
      emailPrimary: false,
    });
    await expectError(response, 400, "OAUTH_FAILED");
  });

  it("rejects a callback body with a short verifier with 422 VALIDATION", async () => {
    const response = await request(
      "/api/v1/oauth/callback",
      jsonInit({ code: "mock-auth-code", codeVerifier: "short", state: genToken() }),
    );
    await expectError(response, 422, "VALIDATION");
  });
});

describe("oauth rate limiting", () => {
  it("blocks the 11th request in a 10 minute window with retryAfterSeconds", async () => {
    const ip = freshIp();
    const state = genToken();
    const codeChallenge = await s256Challenge(genToken());

    for (let hit = 0; hit < 10; hit += 1) {
      const response = await request(
        "/api/v1/oauth/start",
        jsonInit(
          {
            state: state.slice(0, 42) + hit.toString(36).padStart(1, "0"),
            codeChallenge,
            redirectUri: LOOPBACK,
          },
          { ip },
        ),
      );
      expect(response.status).toBe(200);
    }

    const blocked = await request(
      "/api/v1/oauth/start",
      jsonInit({ state, codeChallenge, redirectUri: LOOPBACK }, { ip }),
    );
    expect(blocked.status).toBe(429);
    const body = ZErrorEnvelope.parse(await blocked.json());
    expect(body.error.code).toBe("RATE_LIMITED");
    const details = z.object({ retryAfterSeconds: z.number() }).parse(body.error.details);
    expect(details.retryAfterSeconds).toBeGreaterThan(0);
    expect(details.retryAfterSeconds).toBeLessThanOrEqual(600);
  });

  it("counts the CLI callback against the same ip bucket", async () => {
    const ip = freshIp();
    for (let hit = 0; hit < 9; hit += 1) {
      const response = await request(
        "/api/v1/oauth/start",
        jsonInit(
          {
            state: genToken(),
            codeChallenge: await s256Challenge(genToken()),
            redirectUri: LOOPBACK,
          },
          { ip },
        ),
      );
      expect(response.status).toBe(200);
    }

    const callback = await request(
      "/api/v1/oauth/callback",
      jsonInit({ code: "mock-auth-code", codeVerifier: genToken(), state: genToken() }, { ip }),
    );
    await expectError(callback, 400, "BAD_STATE");

    const blocked = await request(
      "/api/v1/oauth/start",
      jsonInit(
        {
          state: genToken(),
          codeChallenge: await s256Challenge(genToken()),
          redirectUri: LOOPBACK,
        },
        { ip },
      ),
    );
    expect(blocked.status).toBe(429);

    const blockedCallback = await request(
      "/api/v1/oauth/callback",
      jsonInit({ code: "mock-auth-code", codeVerifier: genToken(), state: genToken() }, { ip }),
    );
    await expectError(blockedCallback, 429, "RATE_LIMITED");
  });
});

describe("GET /api/v1/oauth/web/callback", () => {
  async function webChallenge(): Promise<{ state: string; verifier: string }> {
    const { state, codeChallenge } = await startWebChallenge(db, WEB_REDIRECT);
    const [row] = await db
      .select({ codeVerifier: oauthChallenges.codeVerifier })
      .from(oauthChallenges)
      .where(eq(oauthChallenges.state, state))
      .limit(1);
    if (row?.codeVerifier === null || row?.codeVerifier === undefined) {
      throw new Error("web challenge must store its verifier");
    }
    expect(await s256Challenge(row.codeVerifier)).toBe(codeChallenge);
    return { state, verifier: row.codeVerifier };
  }

  function webRequest(state: string, code = "mock-auth-code"): Promise<Response> {
    const query = new URLSearchParams({ code, state });
    return request(`/api/v1/oauth/web/callback?${query.toString()}`, {
      headers: { "cf-connecting-ip": freshIp() },
    });
  }

  it("logs the owner in, sets the session cookie and redirects to /admin", async () => {
    const owner = await seedSlot({ role: "owner" });
    mock.setIdentity({
      id: accountId(),
      login: "web-owner",
      email: emailOf(owner),
      name: "Web Owner",
    });
    const { state } = await webChallenge();

    const response = await webRequest(state);
    expect(response.status).toBe(302);
    expect(response.headers.get("location")).toBe("/admin");

    const cookie = response.headers.get("set-cookie") ?? "";
    expect(cookie).toContain("HttpOnly");
    expect(cookie).toContain("Secure");
    expect(cookie).toContain("SameSite=Lax");
    expect(cookie).toContain("Max-Age=86400");

    const token = cookieToken(response);
    const me = await meWithToken(token);
    expect(me.status).toBe(200);
    expect(await me.json()).toMatchObject({ user: { id: owner.id, role: "owner" } });

    expect((await slottedUser(owner.id)).githubLogin).toBe("web-owner");
    expect(await challengeExists(state)).toBe(false);
  });

  it("rejects a slotted non-owner with error=FORBIDDEN and no session", async () => {
    const slot = await seedSlot({ role: "user" });
    mock.setIdentity({
      id: accountId(),
      login: "web-user",
      email: emailOf(slot),
      name: "Web User",
    });
    const { state } = await webChallenge();

    const response = await webRequest(state);
    expect(response.status).toBe(302);
    expect(response.headers.get("location")).toBe("/admin/login?error=FORBIDDEN");
    expect(response.headers.get("set-cookie")).toBeNull();
    expect(await sessionCount(slot.id)).toBe(0);
    expect((await slottedUser(slot.id)).githubId).toBeNull();
  });

  it("redirects an unknown state to error=BAD_STATE", async () => {
    const response = await webRequest(genToken());
    expect(response.status).toBe(302);
    expect(response.headers.get("location")).toBe("/admin/login?error=BAD_STATE");
  });

  it("redirects a missing code to error=BAD_STATE", async () => {
    const { state } = await webChallenge();
    const response = await request(`/api/v1/oauth/web/callback?state=${state}`, {
      headers: { "cf-connecting-ip": freshIp() },
    });
    expect(response.status).toBe(302);
    expect(response.headers.get("location")).toBe("/admin/login?error=BAD_STATE");
  });

  it("rejects a challenge row without a server-side verifier", async () => {
    const state = genToken();
    await db.insert(oauthChallenges).values({
      state,
      codeChallenge: await s256Challenge(genToken()),
      codeVerifier: null,
      redirectUri: WEB_REDIRECT,
      createdAt: Date.now(),
      expiresAt: Date.now() + 600_000,
    });

    const response = await webRequest(state);
    expect(response.status).toBe(302);
    expect(response.headers.get("location")).toBe("/admin/login?error=BAD_STATE");
    expect(await challengeExists(state)).toBe(false);
  });

  it("redirects a GitHub failure to error=OAUTH_FAILED", async () => {
    const owner = await seedSlot({ role: "owner" });
    mock.setIdentity({ id: accountId(), login: "web-fail", email: emailOf(owner) });
    mock.failTokenEndpoint(500);
    const { state } = await webChallenge();

    const response = await webRequest(state);
    expect(response.status).toBe(302);
    expect(response.headers.get("location")).toBe("/admin/login?error=OAUTH_FAILED");
  });

  it("redirects an account mismatch to error=ACCOUNT_MISMATCH", async () => {
    const owner = await seedSlot({ role: "owner", githubId: "7001" });
    mock.setIdentity({ id: accountId(), login: "different", email: emailOf(owner) });
    const { state } = await webChallenge();

    const response = await webRequest(state);
    expect(response.status).toBe(302);
    expect(response.headers.get("location")).toBe("/admin/login?error=ACCOUNT_MISMATCH");
    expect(await sessionCount(owner.id)).toBe(0);
  });

  it("rate-limits the web callback too", async () => {
    const ip = freshIp();
    for (let hit = 0; hit < 10; hit += 1) {
      const response = await request(
        "/api/v1/oauth/start",
        jsonInit(
          {
            state: genToken(),
            codeChallenge: await s256Challenge(genToken()),
            redirectUri: LOOPBACK,
          },
          { ip },
        ),
      );
      expect(response.status).toBe(200);
    }

    const response = await request(`/api/v1/oauth/web/callback?code=c&state=${genToken()}`, {
      headers: { "cf-connecting-ip": ip },
    });
    expect(response.status).toBe(302);
    expect(response.headers.get("location")).toBe("/admin/login?error=RATE_LIMITED");
  });
});

describe("exchangeCode + fetchIdentity", () => {
  const config = { COON_GITHUB_CLIENT_ID: CLIENT_ID, COON_GITHUB_CLIENT_SECRET: "test-secret" };

  it("sends the verifier in the token exchange form", async () => {
    const token = await exchangeCode("the-code", LOOPBACK, "the-verifier", config);
    expect(token).toBe("mock-access-token");
    const body = new URLSearchParams(mock.lastTokenRequest() ?? "");
    expect(body.get("code")).toBe("the-code");
    expect(body.get("redirect_uri")).toBe(LOOPBACK);
    expect(body.get("code_verifier")).toBe("the-verifier");
  });

  it("rejects a non-string id with reason user_fetch_failed", async () => {
    mock.setIdentity({ id: 0, login: "zero" });
    await expect(fetchIdentity("token")).rejects.toMatchObject({ reason: "user_fetch_failed" });
  });

  it("lowercases login and email", async () => {
    mock.setIdentity({ id: accountId(), login: "OctoCat", email: "Mixed@Test.DEV" });
    const identity = await fetchIdentity("token");
    expect(identity).toMatchObject({ login: "octocat", email: "mixed@test.dev" });
  });
});

describe("sessions", () => {
  async function loginFor(identity: TIdentityFixture): Promise<{ userId: string; token: string }> {
    const response = await cliLogin(identity);
    expect(response.response.status).toBe(200);
    const login = loginBody(await response.response.json());
    return { userId: login.user.id, token: login.token };
  }

  it("logout kills the presented session and audits it", async () => {
    const slot = await seedSlot({});
    const { token } = await loginFor({
      id: accountId(),
      login: "logout",
      email: emailOf(slot),
      name: "Logout",
    });

    const response = await request("/api/v1/auth/logout", {
      method: "POST",
      headers: { Authorization: `Bearer ${token}`, "cf-connecting-ip": freshIp() },
    });
    expect(response.status).toBe(200);
    expect(await response.json()).toEqual({ ok: true });

    expect((await meWithToken(token)).status).toBe(401);
    expect(await sessionCount(slot.id)).toBe(0);
    expect((await auditRows(slot.id)).map((row) => row.action)).toContain("logout");
  });

  it("deletes the session on the session row and nothing else", async () => {
    const slot = await seedSlot({});
    const id = accountId();
    const email = emailOf(slot);
    const first = await loginFor({ id, login: "multi", email, name: "Multi" });
    const second = await loginFor({ id, login: "multi", email, name: "Multi" });

    const response = await request("/api/v1/auth/logout", {
      method: "POST",
      headers: { Authorization: `Bearer ${first.token}`, "cf-connecting-ip": freshIp() },
    });
    expect(response.status).toBe(200);

    expect((await meWithToken(first.token)).status).toBe(401);
    expect((await meWithToken(second.token)).status).toBe(200);
    expect(await sessionCount(slot.id)).toBe(1);
  });

  it("kills the token when the slot is deleted", async () => {
    const slot = await seedSlot({});
    const { token } = await loginFor({
      id: accountId(),
      login: "deleted",
      email: emailOf(slot),
      name: "Deleted",
    });

    // Slot deletion revokes sessions then drops the row (admin wave owns the route).
    await db.delete(sessions).where(eq(sessions.userId, slot.id));
    await db.delete(users).where(eq(users.id, slot.id));

    await expectError(await meWithToken(token), 401, "UNAUTHORIZED");
    expect(await sessionCount(slot.id)).toBe(0);
  });

  it("rejects an expired session and deletes the stale row", async () => {
    const slot = await seedSlot({});
    const { token } = await loginFor({
      id: accountId(),
      login: "expired-session",
      email: emailOf(slot),
    });

    await env.DB.prepare("UPDATE sessions SET expires_at = ? WHERE user_id = ?")
      .bind(Date.now() - 1, slot.id)
      .run();

    await expectError(await meWithToken(token), 401, "UNAUTHORIZED");
    expect(await sessionCount(slot.id)).toBe(0);
  });

  it("keeps the session TTL at exactly one day", async () => {
    const slot = await seedSlot({});
    const response = await cliLogin({
      id: accountId(),
      login: "ttl",
      email: emailOf(slot),
    });
    expect(response.response.status).toBe(200);
    const login = loginBody(await response.response.json());

    const row = await env.DB.prepare(
      "SELECT created_at, expires_at FROM sessions WHERE user_id = ?",
    )
      .bind(slot.id)
      .first<{ created_at: number; expires_at: number }>();
    expect(row?.expires_at).toBe((row?.created_at ?? 0) + DAY_MS);
    expect(login.expiresAt).toBe(row?.expires_at);
  });
});
