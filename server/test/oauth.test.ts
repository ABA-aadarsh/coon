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
import { GoogleError, verifyIdToken } from "../src/lib/google";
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
  installGoogleMock,
  type TGoogleMock,
  type TIdTokenClaims,
  uninstallGoogleMock,
} from "./google-mock";

/**
 * OAuth + slot + session integration over the real D1 schema and the real
 * route handlers; only Google is mocked (plans/12-server-testing.md). The test
 * app mounts the routers exactly as a later wave will mount them on `/`.
 */

const BASE = "https://coon.test";

const CLIENT_ID = "test-client-id";

const DAY_MS = 86_400_000;

const ENV: TWorkerEnv = {
  COON_SERVER_NAME: "coon",
  COON_OWNER_EMAIL: "owner@test.dev",
  COON_MASTER_KEY: "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=",
  COON_GOOGLE_CLIENT_ID: CLIENT_ID,
  COON_GOOGLE_CLIENT_SECRET: "test-secret",
  DB: env.DB,
};

const app = new Hono<HonoAppEnv>();
app.route("/", oauthRouter);
app.route("/", meRouter);

const db = getClient(env.DB);

let mock: TGoogleMock;

beforeAll(async () => {
  await applyD1Migrations(env.DB, env.TEST_MIGRATIONS);
  mock = await installGoogleMock({ clientId: CLIENT_ID });
});

afterEach(() => {
  mock.reset();
});

afterAll(() => {
  uninstallGoogleMock();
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
    jsonInit({ state, codeChallenge: await s256Challenge(verifier) }, { ip }),
  );
  expect(response.status).toBe(200);
  return { state, verifier };
}

/** Runs the CLI flow end-to-end for the mock's configured claims. */
async function cliLogin(
  claims: TIdTokenClaims,
  ip: string = freshIp(),
): Promise<{ response: Response; state: string; verifier: string }> {
  mock.setIdTokenClaims(claims);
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
  readonly email: string;
  readonly googleSub: string | null;
};

async function seedSlot(input: {
  readonly role?: TRole;
  readonly googleSub?: string;
  readonly name?: string;
}): Promise<TSeedSlot> {
  const id = crypto.randomUUID();
  const now = Date.now();
  const email = `slot-${id}@test.dev`;
  await db.insert(users).values({
    id,
    email,
    googleSub: input.googleSub ?? null,
    name: input.name ?? null,
    role: input.role ?? "user",
    createdAt: now,
    updatedAt: now,
  });
  return { id, email, googleSub: input.googleSub ?? null };
}

async function slottedUser(id: string): Promise<{
  email: string;
  googleSub: string | null;
  name: string | null;
}> {
  const [row] = await db
    .select({ email: users.email, googleSub: users.googleSub, name: users.name })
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
  it("stores the challenge with a 10 minute TTL and no verifier", async () => {
    const state = genToken();
    const codeChallenge = await s256Challenge(genToken());
    const before = Date.now();

    const response = await request("/api/v1/oauth/start", jsonInit({ state, codeChallenge }));
    expect(response.status).toBe(200);
    expect(await response.json()).toEqual({ ok: true });

    const [row] = await db
      .select({
        codeChallenge: oauthChallenges.codeChallenge,
        codeVerifier: oauthChallenges.codeVerifier,
        expiresAt: oauthChallenges.expiresAt,
      })
      .from(oauthChallenges)
      .where(eq(oauthChallenges.state, state))
      .limit(1);
    expect(row?.codeChallenge).toBe(codeChallenge);
    expect(row?.codeVerifier).toBeNull();
    expect(row?.expiresAt).toBeGreaterThanOrEqual(before + 600_000);
  });

  it("rejects a state shorter than 43 chars with 422 VALIDATION", async () => {
    const state = "too-short";

    const response = await request(
      "/api/v1/oauth/start",
      jsonInit({ state, codeChallenge: "x".repeat(43) }),
    );
    await expectError(response, 422, "VALIDATION");
    expect(await challengeExists(state)).toBe(false);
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
  it("rejects an unslotted email with 403 SLOT_NOT_FOUND and no session", async () => {
    const { response, state } = await cliLogin({
      sub: "google-sub-unslotted",
      email: "unslotted@test.dev",
      name: "Nobody",
    });

    await expectError(response, 403, "SLOT_NOT_FOUND");
    expect(await challengeExists(state)).toBe(false);
  });

  it("binds the sub on first login, audits slot.claimed + login, and mints a working session", async () => {
    const slot = await seedSlot({});
    const claims = { sub: "google-sub-first", email: slot.email, name: "First Login" };

    const { response, state } = await cliLogin(claims);
    expect(response.status).toBe(200);

    const login = loginBody(await response.json());
    expect(login.token).toHaveLength(43);
    expect(login.expiresAt).toBeGreaterThan(Date.now());
    expect(login.user).toMatchObject({
      id: slot.id,
      email: slot.email,
      name: "First Login",
      role: "user",
    });

    const persisted = await slottedUser(slot.id);
    expect(persisted.googleSub).toBe("google-sub-first");
    expect(persisted.name).toBe("First Login");

    const audits = await auditRows(slot.id);
    expect(audits.map((row) => row.action).sort()).toEqual(["login", "slot.claimed"]);
    const claimedRow = audits.find((row) => row.action === "slot.claimed");
    expect(JSON.parse(claimedRow?.meta ?? "{}")).toEqual({ email: slot.email });

    expect(await challengeExists(state)).toBe(false);
    expect(await sessionCount(slot.id)).toBe(1);

    const me = await meWithToken(login.token);
    expect(me.status).toBe(200);
    expect(await me.json()).toMatchObject({ user: { id: slot.id, role: "user" }, scopes: [] });
  });

  it("accepts a claimed slot with the same sub and refreshes the name", async () => {
    const slot = await seedSlot({ googleSub: "google-sub-same", name: "Old Name" });

    const { response } = await cliLogin({
      sub: "google-sub-same",
      email: slot.email,
      name: "New Name",
    });
    expect(response.status).toBe(200);
    loginBody(await response.json());

    expect((await slottedUser(slot.id)).name).toBe("New Name");
    const actions = (await auditRows(slot.id)).map((row) => row.action);
    expect(actions).toEqual(["login"]);
    expect(await sessionCount(slot.id)).toBe(1);
  });

  it("blocks a different sub with 403 SUB_MISMATCH, audits it, and creates no session", async () => {
    const slot = await seedSlot({ googleSub: "google-sub-original" });

    const { response, state } = await cliLogin({
      sub: "google-sub-recreated",
      email: slot.email,
      name: "Impostor",
    });

    await expectError(response, 403, "SUB_MISMATCH");
    expect((await slottedUser(slot.id)).googleSub).toBe("google-sub-original");
    expect(await sessionCount(slot.id)).toBe(0);
    expect(await challengeExists(state)).toBe(false);

    const mismatch = (await auditRows(slot.id)).find((row) => row.action === "slot.sub_mismatch");
    expect(JSON.parse(mismatch?.meta ?? "{}")).toEqual({ email: slot.email });
  });

  it("rejects a reused state with 400 BAD_STATE", async () => {
    const slot = await seedSlot({});
    const claims = { sub: "google-sub-reuse", email: slot.email, name: "Reuse" };
    const { state, verifier } = await cliLogin(claims);
    mock.setIdTokenClaims(claims);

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

    const { response } = await cliLogin({ sub: "google-sub-bad-code", email: slot.email });
    await expectError(response, 400, "OAUTH_FAILED");
    expect(await sessionCount(slot.id)).toBe(0);
    expect((await slottedUser(slot.id)).googleSub).toBeNull();

    // The challenge survives, so a retry with a good exchange still works.
    mock.restoreTokenEndpoint();
    const retry = await cliLogin({ sub: "google-sub-bad-code", email: slot.email });
    expect(retry.response.status).toBe(200);
  });

  it("rejects an unverified email with 400 OAUTH_FAILED", async () => {
    const slot = await seedSlot({});

    const { response } = await cliLogin({
      sub: "google-sub-unverified",
      email: slot.email,
      emailVerified: false,
    });
    await expectError(response, 400, "OAUTH_FAILED");
    expect((await slottedUser(slot.id)).googleSub).toBeNull();
  });

  it("recovers from one bad signature by refreshing the cached JWKS", async () => {
    const slot = await seedSlot({});
    const claims = { sub: "google-sub-corrupt", email: slot.email, name: "Corrupt" };
    mock.setIdTokenClaims(claims);
    mock.corruptNextSignature();

    const { state, verifier } = await startChallenge();
    const failed = await request(
      "/api/v1/oauth/callback",
      jsonInit({ code: "mock-auth-code", codeVerifier: verifier, state }),
    );
    await expectError(failed, 400, "OAUTH_FAILED");

    // Same challenge, good signature: the login succeeds.
    const good = await request(
      "/api/v1/oauth/callback",
      jsonInit({ code: "mock-auth-code", codeVerifier: verifier, state }),
    );
    expect(good.status).toBe(200);
    expect((await slottedUser(slot.id)).googleSub).toBe("google-sub-corrupt");
  });

  it("picks up rotated signing keys by refreshing once", async () => {
    const slot = await seedSlot({});
    mock.setIdTokenClaims({ sub: "google-sub-rotated", email: slot.email, name: "Rotated" });
    await mock.rotateKeys();

    const { response } = await cliLogin({
      sub: "google-sub-rotated",
      email: slot.email,
      name: "Rotated",
    });
    expect(response.status).toBe(200);
    expect((await slottedUser(slot.id)).googleSub).toBe("google-sub-rotated");
  });

  it("rejects an expired id_token with 400 OAUTH_FAILED", async () => {
    const slot = await seedSlot({});

    const { response } = await cliLogin({
      sub: "google-sub-expired-token",
      email: slot.email,
      expiresInSeconds: -60,
    });
    await expectError(response, 400, "OAUTH_FAILED");
    expect((await slottedUser(slot.id)).googleSub).toBeNull();
  });

  it("rejects a wrong audience or issuer with 400 OAUTH_FAILED", async () => {
    const slot = await seedSlot({});

    const wrongAudience = await cliLogin({
      sub: "google-sub-aud",
      email: slot.email,
      audience: "someone-else",
      name: null,
    });
    await expectError(wrongAudience.response, 400, "OAUTH_FAILED");

    const wrongIssuer = await cliLogin({
      sub: "google-sub-iss",
      email: slot.email,
      issuer: "https://evil.test",
      name: null,
    });
    await expectError(wrongIssuer.response, 400, "OAUTH_FAILED");
  });

  it("rejects empty sub or email claims with 400 OAUTH_FAILED", async () => {
    const slot = await seedSlot({});

    const emptySub = await cliLogin({ sub: "", email: slot.email });
    await expectError(emptySub.response, 400, "OAUTH_FAILED");

    const emptyEmail = await cliLogin({ sub: "google-sub-empty-email", email: "" });
    await expectError(emptyEmail.response, 400, "OAUTH_FAILED");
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
          { state: state.slice(0, 42) + hit.toString(36).padStart(1, "0"), codeChallenge },
          { ip },
        ),
      );
      expect(response.status).toBe(200);
    }

    const blocked = await request(
      "/api/v1/oauth/start",
      jsonInit({ state, codeChallenge }, { ip }),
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
        jsonInit({ state: genToken(), codeChallenge: await s256Challenge(genToken()) }, { ip }),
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
      jsonInit({ state: genToken(), codeChallenge: await s256Challenge(genToken()) }, { ip }),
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
    const { state, codeChallenge } = await startWebChallenge(db);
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
    mock.setIdTokenClaims({ sub: "google-sub-web-owner", email: owner.email, name: "Web Owner" });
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

    expect((await slottedUser(owner.id)).googleSub).toBe("google-sub-web-owner");
    expect(await challengeExists(state)).toBe(false);
  });

  it("rejects a slotted non-owner with error=FORBIDDEN and no session", async () => {
    const slot = await seedSlot({ role: "user" });
    mock.setIdTokenClaims({ sub: "google-sub-web-user", email: slot.email, name: "Web User" });
    const { state } = await webChallenge();

    const response = await webRequest(state);
    expect(response.status).toBe(302);
    expect(response.headers.get("location")).toBe("/admin/login?error=FORBIDDEN");
    expect(response.headers.get("set-cookie")).toBeNull();
    expect(await sessionCount(slot.id)).toBe(0);
    expect((await slottedUser(slot.id)).googleSub).toBeNull();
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
      createdAt: Date.now(),
      expiresAt: Date.now() + 600_000,
    });

    const response = await webRequest(state);
    expect(response.status).toBe(302);
    expect(response.headers.get("location")).toBe("/admin/login?error=BAD_STATE");
    expect(await challengeExists(state)).toBe(false);
  });

  it("redirects a Google failure to error=OAUTH_FAILED", async () => {
    const owner = await seedSlot({ role: "owner" });
    mock.setIdTokenClaims({ sub: "google-sub-web-fail", email: owner.email });
    mock.failTokenEndpoint(500);
    const { state } = await webChallenge();

    const response = await webRequest(state);
    expect(response.status).toBe(302);
    expect(response.headers.get("location")).toBe("/admin/login?error=OAUTH_FAILED");
  });

  it("redirects a sub mismatch to error=SUB_MISMATCH", async () => {
    const owner = await seedSlot({ role: "owner", googleSub: "google-sub-bound" });
    mock.setIdTokenClaims({ sub: "google-sub-different", email: owner.email });
    const { state } = await webChallenge();

    const response = await webRequest(state);
    expect(response.status).toBe(302);
    expect(response.headers.get("location")).toBe("/admin/login?error=SUB_MISMATCH");
    expect(await sessionCount(owner.id)).toBe(0);
  });

  it("rate-limits the web callback too", async () => {
    const ip = freshIp();
    for (let hit = 0; hit < 10; hit += 1) {
      const response = await request(
        "/api/v1/oauth/start",
        jsonInit({ state: genToken(), codeChallenge: await s256Challenge(genToken()) }, { ip }),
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

describe("verifyIdToken", () => {
  it("rejects a token that is not a three-part JWT", async () => {
    await expect(verifyIdToken("not-a-jwt", CLIENT_ID)).rejects.toBeInstanceOf(GoogleError);
  });

  it("rejects a header that is not RS256", async () => {
    const header = btoa(JSON.stringify({ alg: "HS256", kid: "x" }))
      .replaceAll("+", "-")
      .replaceAll("/", "_")
      .replace(/=+$/, "");
    await expect(verifyIdToken(`${header}.${header}.${header}`, CLIENT_ID)).rejects.toMatchObject({
      reason: "id_token_malformed",
    });
  });

  it("rejects a payload segment that is not JSON", async () => {
    const header = btoa(JSON.stringify({ alg: "RS256", kid: "any" }))
      .replaceAll("+", "-")
      .replaceAll("/", "_")
      .replace(/=+$/, "");
    const notJson = btoa("not-json").replaceAll("+", "-").replaceAll("/", "_").replace(/=+$/, "");
    await expect(verifyIdToken(`${header}.${notJson}.AAAA`, CLIENT_ID)).rejects.toMatchObject({
      reason: "id_token_malformed",
    });
  });

  it("rejects an unknown key id with reason id_token_signature", async () => {
    const header = btoa(JSON.stringify({ alg: "RS256", kid: "unknown-kid" }))
      .replaceAll("+", "-")
      .replaceAll("/", "_")
      .replace(/=+$/, "");
    const payload = btoa(JSON.stringify({ iss: "https://accounts.google.com" }));
    await expect(
      verifyIdToken(
        `${header}.${payload.replaceAll("+", "-").replaceAll("/", "_").replace(/=+$/, "")}.AAAA`,
        CLIENT_ID,
      ),
    ).rejects.toMatchObject({ reason: "id_token_signature" });
  });
});

describe("sessions", () => {
  async function loginFor(claims: TIdTokenClaims): Promise<{ userId: string; token: string }> {
    const response = await cliLogin(claims);
    expect(response.response.status).toBe(200);
    const login = loginBody(await response.response.json());
    return { userId: login.user.id, token: login.token };
  }

  it("logout kills the presented session and audits it", async () => {
    const slot = await seedSlot({});
    const { token } = await loginFor({
      sub: "google-sub-logout",
      email: slot.email,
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
    const first = await loginFor({ sub: "google-sub-multi", email: slot.email, name: "Multi" });
    const second = await loginFor({ sub: "google-sub-multi", email: slot.email, name: "Multi" });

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
      sub: "google-sub-deleted",
      email: slot.email,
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
    const { token } = await loginFor({ sub: "google-sub-expired-session", email: slot.email });

    await env.DB.prepare("UPDATE sessions SET expires_at = ? WHERE user_id = ?")
      .bind(Date.now() - 1, slot.id)
      .run();

    await expectError(await meWithToken(token), 401, "UNAUTHORIZED");
    expect(await sessionCount(slot.id)).toBe(0);
  });

  it("keeps the session TTL at exactly one day", async () => {
    const slot = await seedSlot({});
    const response = await cliLogin({ sub: "google-sub-ttl", email: slot.email });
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
