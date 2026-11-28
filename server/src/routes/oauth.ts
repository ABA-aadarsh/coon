import { eq } from "drizzle-orm";
import { type Context, Hono } from "hono";
import { setCookie } from "hono/cookie";
import { z } from "zod";
import type { TDb } from "../db/client";
import { getClient } from "../db/client";
import { oauthChallenges, users } from "../db/schema";
import { getEnv, type TServerEnv, type TWorkerEnv } from "../env";
import { writeAudit } from "../lib/audit";
import { genToken, s256Challenge } from "../lib/crypto";
import { ERROR_STATUS, errorResponse, type TFieldError, validationError } from "../lib/errors";
import { exchangeCode, type TGoogleIdentity, verifyIdToken } from "../lib/google";
import { checkRate, type TRateDecision } from "../lib/rate";
import { create } from "../lib/sessions";
import { ZUser } from "../types";

/**
 * OAuth routes (plans/04-auth.md, plans/05-server-api.md):
 *
 * - `POST /api/v1/oauth/start` — CLI stores state + S256 challenge.
 * - `POST /api/v1/oauth/callback` — CLI hands over code + verifier.
 * - `GET /api/v1/oauth/web/callback` — owner web UI; redirects, cookie session.
 *
 * All three are rate-limited per IP (bucket `oauth:<ip>`, 10 requests / 10 min).
 * Every failure path logs `oauth_callback_fail` with a reason only — never the
 * code, token, verifier, state or email.
 */

const OAUTH_RATE_WINDOW_MS = 600_000;

const OAUTH_RATE_MAX = 10;

/** OAuth challenges (state rows) live for 10 minutes, CLI and web alike. */
const CHALLENGE_TTL_MS = 600_000;

/** CLI loopback redirect — fixed port, registered once with Google (plans/09-cli-auth.md). */
const CLI_REDIRECT_URI = "http://127.0.0.1:51789/callback";

const SESSION_COOKIE = "coon_session";

const SESSION_COOKIE_MAX_AGE_S = 86_400;

const ZOauthStart = z.object({
  state: z.string().min(43).max(1024),
  codeChallenge: z.string().min(43).max(128),
});

const ZOauthCallback = z.object({
  code: z.string().min(1),
  codeVerifier: z.string().min(43).max(128),
  state: z.string().min(43),
});

/** Successful CLI login (plans/05-server-api.md). */
export const ZLoginResponse = z.object({
  token: z.string(),
  expiresAt: z.number(),
  user: ZUser,
});

export type TLoginResponse = z.infer<typeof ZLoginResponse>;

/** The challenge handed to the web login page so it can build the Google URL. */
export type TWebChallenge = {
  readonly state: string;
  readonly codeChallenge: string;
};

type TOauthEnv = { Bindings: TWorkerEnv };

type TOauthContext = Context<TOauthEnv>;

type TLoginErrorCode =
  | "BAD_STATE"
  | "OAUTH_FAILED"
  | "SLOT_NOT_FOUND"
  | "SUB_MISMATCH"
  | "FORBIDDEN";

const LOGIN_ERROR_MESSAGES: Readonly<Record<TLoginErrorCode, string>> = {
  BAD_STATE: "login state is missing or expired",
  OAUTH_FAILED: "google login failed",
  SLOT_NOT_FOUND: "no slot for this email — ask a coon admin to create one",
  SUB_MISMATCH: "google account no longer matches this slot — ask an admin to reset it",
  FORBIDDEN: "owner only",
};

type TLoginAttempt = {
  readonly mode: "cli" | "web";
  readonly code: string;
  readonly state: string;
  readonly codeVerifier: string | null;
  readonly redirectUri: string;
  readonly ip: string | null;
  readonly userAgent: string | null;
};

type TLoginResult =
  | { readonly ok: true; readonly login: TLoginResponse }
  | { readonly ok: false; readonly code: TLoginErrorCode };

/** OAuth challenge row lookup, restricted to the columns the flows need. */
type TChallengeRow = {
  readonly codeVerifier: string | null;
  readonly expiresAt: number;
};

export const oauthRouter = new Hono<TOauthEnv>();

oauthRouter.post("/api/v1/oauth/start", async (c) => {
  const db = getClient(c.env.DB);

  const decision = await checkOauthRate(db, c);
  if (!decision.allowed) {
    return rateLimitedResponse(c, decision);
  }

  const body = await readJson(c, ZOauthStart);
  if (!body.ok) {
    return body.response;
  }

  const now = Date.now();
  await db.insert(oauthChallenges).values({
    state: body.data.state,
    codeChallenge: body.data.codeChallenge,
    // CLI flow: the verifier never leaves the client (plans/04-auth.md).
    codeVerifier: null,
    createdAt: now,
    expiresAt: now + CHALLENGE_TTL_MS,
  });

  console.log(JSON.stringify({ event: "oauth_start", mode: "cli" }));
  return c.json({ ok: true });
});

oauthRouter.post("/api/v1/oauth/callback", async (c) => {
  const env = getEnv(c);
  const db = getClient(c.env.DB);

  const decision = await checkOauthRate(db, c);
  if (!decision.allowed) {
    return rateLimitedResponse(c, decision);
  }

  const body = await readJson(c, ZOauthCallback);
  if (!body.ok) {
    return body.response;
  }

  const result = await completeLogin(db, env, {
    mode: "cli",
    code: body.data.code,
    state: body.data.state,
    codeVerifier: body.data.codeVerifier,
    redirectUri: CLI_REDIRECT_URI,
    ip: c.req.header("cf-connecting-ip") ?? null,
    userAgent: c.req.header("user-agent") ?? null,
  });

  if (!result.ok) {
    return c.json(
      errorResponse(result.code, LOGIN_ERROR_MESSAGES[result.code]),
      ERROR_STATUS[result.code],
    );
  }
  return c.json(ZLoginResponse.parse(result.login));
});

oauthRouter.get("/api/v1/oauth/web/callback", async (c) => {
  const env = getEnv(c);
  const db = getClient(c.env.DB);

  const decision = await checkOauthRate(db, c);
  if (!decision.allowed) {
    return redirectToLogin(c, "RATE_LIMITED");
  }

  const code = c.req.query("code");
  const state = c.req.query("state");
  if (code === undefined || code === "" || state === undefined || state === "") {
    return redirectToLogin(c, "BAD_STATE");
  }

  const origin = new URL(c.req.url).origin;
  const result = await completeLogin(db, env, {
    mode: "web",
    code,
    state,
    // Read from the challenge row inside `completeLogin` (server-side PKCE).
    codeVerifier: null,
    redirectUri: `${origin}/api/v1/oauth/web/callback`,
    ip: c.req.header("cf-connecting-ip") ?? null,
    userAgent: c.req.header("user-agent") ?? null,
  });

  if (!result.ok) {
    return redirectToLogin(c, result.code);
  }

  setCookie(c, SESSION_COOKIE, result.login.token, {
    httpOnly: true,
    secure: true,
    sameSite: "Lax",
    path: "/",
    maxAge: SESSION_COOKIE_MAX_AGE_S,
  });
  return c.redirect("/admin", 302);
});

/**
 * Starts the owner web flow (used by `GET /admin/login` in the admin UI wave):
 * generates state + PKCE verifier server-side, stores the verifier in the
 * challenge row, and returns what the page needs to build the Google URL.
 *
 * Deviation from the phase brief: no `redirectHost` argument — the callback
 * derives its redirect URI from the request host and the schema has no column
 * for it. The return value carries the S256 challenge for the authorize URL.
 */
export async function startWebChallenge(db: TDb, now: number = Date.now()): Promise<TWebChallenge> {
  const verifier = genToken();
  const state = genToken();
  const codeChallenge = await s256Challenge(verifier);

  await db.insert(oauthChallenges).values({
    state,
    codeChallenge,
    codeVerifier: verifier,
    createdAt: now,
    expiresAt: now + CHALLENGE_TTL_MS,
  });

  console.log(JSON.stringify({ event: "oauth_start", mode: "web" }));
  return { state, codeChallenge };
}

/**
 * The shared CLI/web login pipeline: challenge check → Google exchange +
 * verification → slot logic → session + audit (plans/04-auth.md).
 */
async function completeLogin(
  db: TDb,
  env: TServerEnv,
  attempt: TLoginAttempt,
): Promise<TLoginResult> {
  const challenge = await findChallenge(db, attempt.state);
  if (challenge === null) {
    logCallbackFail("bad_state");
    return { ok: false, code: "BAD_STATE" };
  }
  if (challenge.expiresAt < Date.now()) {
    await deleteChallenge(db, attempt.state);
    logCallbackFail("bad_state");
    return { ok: false, code: "BAD_STATE" };
  }

  const codeVerifier = attempt.mode === "web" ? challenge.codeVerifier : attempt.codeVerifier;
  if (codeVerifier === null) {
    await deleteChallenge(db, attempt.state);
    logCallbackFail("bad_state");
    return { ok: false, code: "BAD_STATE" };
  }

  let identity: TGoogleIdentity;
  try {
    const idToken = await exchangeCode(attempt.code, attempt.redirectUri, codeVerifier, env);
    identity = await verifyIdToken(idToken, env.COON_GOOGLE_CLIENT_ID);
  } catch {
    // The challenge row survives: a transient Google failure may be retried
    // inside the 10-minute window (the spec only deletes on slot outcomes).
    logCallbackFail("oauth_failed");
    return { ok: false, code: "OAUTH_FAILED" };
  }

  const [slot] = await db
    .select({
      id: users.id,
      email: users.email,
      name: users.name,
      role: users.role,
      googleSub: users.googleSub,
      createdAt: users.createdAt,
    })
    .from(users)
    .where(eq(users.email, identity.email))
    .limit(1);

  if (slot === undefined) {
    await deleteChallenge(db, attempt.state);
    logCallbackFail("slot_not_found");
    return { ok: false, code: "SLOT_NOT_FOUND" };
  }

  if (attempt.mode === "web" && slot.role !== "owner") {
    // No mutation and no session for a non-owner web login (plans/04-auth.md).
    await deleteChallenge(db, attempt.state);
    logCallbackFail("forbidden");
    return { ok: false, code: "FORBIDDEN" };
  }

  if (slot.googleSub !== null && slot.googleSub !== identity.sub) {
    await writeAudit(db, {
      actorId: slot.id,
      action: "slot.sub_mismatch",
      meta: { email: identity.email },
      ...requestMeta(attempt),
    });
    await deleteChallenge(db, attempt.state);
    logCallbackFail("sub_mismatch");
    return { ok: false, code: "SUB_MISMATCH" };
  }

  const now = Date.now();
  const claimed = slot.googleSub === null;
  const name = identity.name ?? slot.name;
  await db
    .update(users)
    .set({
      googleSub: slot.googleSub ?? identity.sub,
      name,
      updatedAt: now,
    })
    .where(eq(users.id, slot.id));

  if (claimed) {
    await writeAudit(db, {
      actorId: slot.id,
      action: "slot.claimed",
      meta: { email: identity.email },
      ...requestMeta(attempt),
    });
  }

  const session = await create(db, slot.id);
  await writeAudit(db, {
    actorId: slot.id,
    action: "login",
    ...requestMeta(attempt),
  });
  await deleteChallenge(db, attempt.state);
  console.log(JSON.stringify({ event: "oauth_callback_ok", userId: slot.id, claimed }));

  return {
    ok: true,
    login: {
      token: session.token,
      expiresAt: session.expiresAt,
      user: {
        id: slot.id,
        email: slot.email,
        name,
        role: slot.role,
        createdAt: slot.createdAt,
        updatedAt: now,
      },
    },
  };
}

async function findChallenge(db: TDb, state: string): Promise<TChallengeRow | null> {
  const [row] = await db
    .select({
      codeVerifier: oauthChallenges.codeVerifier,
      expiresAt: oauthChallenges.expiresAt,
    })
    .from(oauthChallenges)
    .where(eq(oauthChallenges.state, state))
    .limit(1);
  return row ?? null;
}

async function deleteChallenge(db: TDb, state: string): Promise<void> {
  await db.delete(oauthChallenges).where(eq(oauthChallenges.state, state));
}

/** Per-IP OAuth counter (plans/04-auth.md); logs `rate_limited` when blocking. */
async function checkOauthRate(db: TDb, c: TOauthContext): Promise<TRateDecision> {
  const ip = c.req.header("cf-connecting-ip") ?? "unknown";
  const decision = await checkRate(
    db,
    `oauth:${ip}`,
    Date.now(),
    OAUTH_RATE_WINDOW_MS,
    OAUTH_RATE_MAX,
  );
  if (!decision.allowed) {
    console.log(JSON.stringify({ event: "rate_limited" }));
  }
  return decision;
}

function rateLimitedResponse(c: TOauthContext, decision: TRateDecision): Response {
  return c.json(
    errorResponse("RATE_LIMITED", "too many login attempts", {
      retryAfterSeconds: decision.retryAfterSeconds ?? 0,
    }),
    ERROR_STATUS.RATE_LIMITED,
  );
}

function redirectToLogin(c: TOauthContext, code: TLoginErrorCode | "RATE_LIMITED"): Response {
  return c.redirect(`/admin/login?error=${code}`, 302);
}

type TBodyResult<T> =
  | { readonly ok: true; readonly data: T }
  | { readonly ok: false; readonly response: Response };

/** Parses the JSON body through the endpoint's schema; failures are 422s. */
async function readJson<T>(c: TOauthContext, schema: z.ZodType<T>): Promise<TBodyResult<T>> {
  let raw: unknown;
  try {
    raw = await c.req.json();
  } catch {
    return { ok: false, response: validationResponse(c, []) };
  }

  const parsed = schema.safeParse(raw);
  if (!parsed.success) {
    const fields = parsed.error.issues.map((issue) => ({
      path: issue.path.join("."),
      message: issue.message,
    }));
    return { ok: false, response: validationResponse(c, fields) };
  }
  return { ok: true, data: parsed.data };
}

/** 422 through the shared envelope (plans/01-standards.md). */
function validationResponse(c: TOauthContext, fields: readonly TFieldError[]): Response {
  return c.json(validationError(fields), ERROR_STATUS.VALIDATION);
}

/** Optional audit columns, omitted entirely when the header is absent. */
function requestMeta(attempt: TLoginAttempt): {
  readonly ip?: string;
  readonly userAgent?: string;
} {
  const meta: { ip?: string; userAgent?: string } = {};
  if (attempt.ip !== null) {
    meta.ip = attempt.ip;
  }
  if (attempt.userAgent !== null) {
    meta.userAgent = attempt.userAgent;
  }
  return meta;
}

function logCallbackFail(reason: string): void {
  console.log(JSON.stringify({ event: "oauth_callback_fail", reason }));
}
