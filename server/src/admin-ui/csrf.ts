import type { Context } from "hono";
import { getCookie } from "hono/cookie";
import { raw } from "hono/html";
import type { HtmlEscapedString } from "hono/utils/html";
import type { HonoAppEnv } from "../middleware/auth";

/**
 * CSRF protection for the owner web UI (plans/11-admin-ui.md).
 *
 * The form token is derived from the session token the browser already holds:
 * `hex(SHA-256(sessionToken + ":" + CSRF_DOMAIN))`. Deriving beats storing a
 * second per-session secret (no schema change, no extra table) and the value is
 * unpredictable to anyone who does not hold the session cookie — a cross-site
 * form post cannot read it. The same derivation runs on render and on verify,
 * so no server state is needed beyond the cookie itself.
 *
 * No `COON_MASTER_KEY` involvement on purpose: the session token is already a
 * 256-bit random secret, and a keyed HMAC would add no strength over a hash of
 * it. Same primitives as `lib/crypto.ts#hashToken` (WebCrypto SHA-256, hex).
 */

/** Owner UI session cookie — the same token `authMiddleware` reads. */
export const SESSION_COOKIE = "coon_session";

/** Domain separator, so the derived value can never equal the session's own hash. */
const CSRF_DOMAIN = "coon-admin-csrf-v1";

/** Derived token shape: lowercase hex SHA-256 (64 chars). */
const CSRF_PATTERN = /^[0-9a-f]{64}$/;

/** The session token presented by the request, cookie only (the UI is cookie-only). */
export function sessionToken(c: Context<HonoAppEnv>): string | null {
  const token = getCookie(c, SESSION_COOKIE);
  return token === undefined || token === "" ? null : token;
}

/** Renders the form token for a session: `hex(SHA-256(token + ":" + domain))`. */
export async function csrfTokenFor(sessionTokenValue: string): Promise<string> {
  const digest = await crypto.subtle.digest(
    "SHA-256",
    new TextEncoder().encode(`${sessionTokenValue}:${CSRF_DOMAIN}`),
  );
  return toHex(new Uint8Array(digest));
}

/**
 * Constant-time comparison of the derived token against the submitted one.
 * Both sides are fixed-length hex digests, so a length check leaks nothing and
 * the XOR loop runs in time independent of where the strings diverge.
 */
export async function verifyCsrf(
  sessionTokenValue: string | null,
  presented: string | undefined,
): Promise<boolean> {
  if (sessionTokenValue === null || presented === undefined) {
    return false;
  }
  const expected = await csrfTokenFor(sessionTokenValue);
  return timingSafeEqualHex(expected, presented.toLowerCase());
}

/**
 * Middleware-ish guard for POST actions: reads the cached form body and checks
 * the `csrf` field against the session cookie. Hono caches the parsed body, so
 * the action handler can parse the same body again for its own fields.
 */
export async function verifyRequestCsrf(c: Context<HonoAppEnv>): Promise<boolean> {
  const body = await c.req.parseBody();
  const submitted = body.csrf;
  return await verifyCsrf(sessionToken(c), typeof submitted === "string" ? submitted : undefined);
}

/**
 * Hidden `<input name="csrf">` for a form. The value is a hex digest, asserted
 * against the digest shape before it is marked as escaped markup — nothing
 * user-supplied can reach `raw()` here.
 */
export function csrfField(csrf: string): HtmlEscapedString {
  if (!CSRF_PATTERN.test(csrf)) {
    throw new Error("invalid csrf token");
  }
  return raw(`<input type="hidden" name="csrf" value="${csrf}">`);
}

function timingSafeEqualHex(left: string, right: string): boolean {
  if (left.length !== right.length) {
    return false;
  }
  let diff = 0;
  for (let index = 0; index < left.length; index += 1) {
    diff |= left.charCodeAt(index) ^ right.charCodeAt(index);
  }
  return diff === 0;
}

function toHex(bytes: Uint8Array): string {
  return bytes.reduce((hex, byte) => hex + byte.toString(16).padStart(2, "0"), "");
}
