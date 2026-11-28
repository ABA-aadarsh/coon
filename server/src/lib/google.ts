/**
 * Google OAuth: authorization-code exchange + ID-token verification
 * (plans/04-auth.md). `fetch` + WebCrypto only — no SDK, no JWT library.
 *
 * Nothing here logs or embeds tokens, codes, verifiers or env values in error
 * messages; every failure is a `GoogleError` whose `reason` the route maps to
 * `OAUTH_FAILED` (plans/05-server-api.md).
 */

const TOKEN_ENDPOINT = "https://oauth2.googleapis.com/token";

const JWKS_URI = "https://www.googleapis.com/oauth2/v3/certs";

/** Google's `iss` claim for ID tokens. */
const ISSUER = "https://accounts.google.com";

/** JWKS cache lifetime; Google rotates signing keys well inside this window. */
const JWKS_TTL_MS = 3_600_000;

/** The fields of the validated worker env this module needs (subset of `TServerEnv`). */
export type TGoogleConfig = {
  readonly COON_GOOGLE_CLIENT_ID: string;
  readonly COON_GOOGLE_CLIENT_SECRET: string;
};

/** Identity a verified ID token yields; the email is always lowercased. */
export type TGoogleIdentity = {
  readonly sub: string;
  readonly email: string;
  readonly name: string | null;
};

export type TGoogleErrorReason =
  | "token_exchange_failed"
  | "id_token_malformed"
  | "id_token_signature"
  | "id_token_claims";

/** Typed Google failure — `reason` never carries token material. */
export class GoogleError extends Error {
  readonly reason: TGoogleErrorReason;

  constructor(reason: TGoogleErrorReason) {
    super(reason);
    this.name = "GoogleError";
    this.reason = reason;
  }
}

type TJwksCache = {
  readonly fetchedAt: number;
  readonly keys: ReadonlyMap<string, JsonWebKey>;
};

let jwksCache: TJwksCache | null = null;

type TSignedToken = {
  readonly header: { readonly kid: string; readonly alg: string };
  readonly signingInput: string;
  readonly signature: Uint8Array;
  readonly payload: unknown;
};

/**
 * Exchanges an authorization `code` at Google's token endpoint and returns the
 * raw `id_token`. The caller verifies it with `verifyIdToken` — this function
 * only checks the transport and the presence of the token.
 */
export async function exchangeCode(
  code: string,
  redirectUri: string,
  codeVerifier: string | null,
  config: TGoogleConfig,
): Promise<string> {
  const form = new URLSearchParams({
    client_id: config.COON_GOOGLE_CLIENT_ID,
    client_secret: config.COON_GOOGLE_CLIENT_SECRET,
    code,
    grant_type: "authorization_code",
    redirect_uri: redirectUri,
  });
  if (codeVerifier !== null) {
    form.set("code_verifier", codeVerifier);
  }

  const response = await postToken(form.toString());
  if (!response.ok) {
    throw new GoogleError("token_exchange_failed");
  }

  let payload: unknown;
  try {
    payload = await response.json();
  } catch {
    throw new GoogleError("token_exchange_failed");
  }
  if (!isRecord(payload) || typeof payload.id_token !== "string" || payload.id_token === "") {
    throw new GoogleError("token_exchange_failed");
  }
  return payload.id_token;
}

/**
 * Verifies an ID token against Google's JWKS and the expected `aud`:
 * RS256 signature (kid lookup, one forced JWKS refresh on failure), `iss`,
 * `aud`, `exp` and `email_verified: true` (plans/04-auth.md).
 */
export async function verifyIdToken(idToken: string, clientId: string): Promise<TGoogleIdentity> {
  const token = decodeJwt(idToken);
  const signingInput = new TextEncoder().encode(token.signingInput);

  let keys = await loadJwks(false);
  let valid = await verifySignature(token, signingInput, keys);
  if (!valid) {
    // Either Google rotated keys or the signature is wrong: refresh once, retry once.
    keys = await loadJwks(true);
    valid = await verifySignature(token, signingInput, keys);
  }
  if (!valid) {
    throw new GoogleError("id_token_signature");
  }

  return claimsToIdentity(token.payload, clientId);
}

/** POSTs the token-endpoint form; network failures become `GoogleError`. */
async function postToken(form: string): Promise<Response> {
  try {
    return await fetch(TOKEN_ENDPOINT, {
      method: "POST",
      headers: { "content-type": "application/x-www-form-urlencoded" },
      body: form,
    });
  } catch {
    throw new GoogleError("token_exchange_failed");
  }
}

/** Cached JWKS, refreshed when stale or when `forceRefresh` asks for it. */
async function loadJwks(forceRefresh: boolean): Promise<ReadonlyMap<string, JsonWebKey>> {
  if (jwksCache !== null && !forceRefresh && Date.now() - jwksCache.fetchedAt < JWKS_TTL_MS) {
    return jwksCache.keys;
  }

  const response = await fetch(JWKS_URI);
  if (!response.ok) {
    throw new GoogleError("id_token_signature");
  }

  let payload: unknown;
  try {
    payload = await response.json();
  } catch {
    throw new GoogleError("id_token_signature");
  }

  const keys = parseJwks(payload);
  jwksCache = { fetchedAt: Date.now(), keys };
  return keys;
}

/** Keeps only RSA signing keys that carry a `kid`, indexed by it. */
function parseJwks(payload: unknown): ReadonlyMap<string, JsonWebKey> {
  const keys = new Map<string, JsonWebKey>();
  if (!isRecord(payload) || !Array.isArray(payload.keys)) {
    return keys;
  }
  for (const entry of payload.keys) {
    const jwk = toRsaJwk(entry);
    if (jwk !== null) {
      keys.set(jwk.kid, jwk);
    }
  }
  return keys;
}

/** Validates the minimum JWK shape we can import; anything else is skipped. */
function toRsaJwk(value: unknown): (JsonWebKey & { readonly kid: string }) | null {
  if (!isRecord(value)) {
    return null;
  }
  const { kty, n, e, kid } = value;
  if (kty !== "RSA" || typeof n !== "string" || typeof e !== "string" || typeof kid !== "string") {
    return null;
  }
  return { kty, n, e, kid, alg: "RS256", use: "sig" };
}

/** RS256 verification of the `header.payload` segment; false on any failure. */
async function verifySignature(
  token: TSignedToken,
  signingInput: Uint8Array,
  keys: ReadonlyMap<string, JsonWebKey>,
): Promise<boolean> {
  const jwk = keys.get(token.header.kid);
  if (jwk === undefined) {
    return false;
  }
  try {
    const key = await crypto.subtle.importKey(
      "jwk",
      jwk,
      { name: "RSASSA-PKCS1-v1_5", hash: "SHA-256" },
      false,
      ["verify"],
    );
    return await crypto.subtle.verify("RSASSA-PKCS1-v1_5", key, token.signature, signingInput);
  } catch {
    return false;
  }
}

/** Splits and decodes the JWT; a malformed token can never reach claims handling. */
function decodeJwt(idToken: string): TSignedToken {
  const segments = idToken.split(".");
  const [rawHeader, rawPayload, rawSignature] = segments;
  if (
    segments.length !== 3 ||
    rawHeader === undefined ||
    rawPayload === undefined ||
    rawSignature === undefined
  ) {
    throw new GoogleError("id_token_malformed");
  }

  const header = parseJsonSegment(rawHeader);
  if (!isRecord(header) || header.alg !== "RS256" || typeof header.kid !== "string") {
    throw new GoogleError("id_token_malformed");
  }

  const payload = parseJsonSegment(rawPayload);
  let signature: Uint8Array;
  try {
    signature = decodeBase64url(rawSignature);
  } catch {
    throw new GoogleError("id_token_malformed");
  }

  return {
    header: { kid: header.kid, alg: header.alg },
    signingInput: `${rawHeader}.${rawPayload}`,
    signature,
    payload,
  };
}

/** Decodes one base64url JWT segment as JSON; failures map to `id_token_malformed`. */
function parseJsonSegment(segment: string): unknown {
  try {
    const parsed: unknown = JSON.parse(new TextDecoder().decode(decodeBase64url(segment)));
    return parsed;
  } catch {
    throw new GoogleError("id_token_malformed");
  }
}

/** Applies the claim rules from plans/04-auth.md to an already-verified payload. */
function claimsToIdentity(payload: unknown, clientId: string): TGoogleIdentity {
  if (!isRecord(payload)) {
    throw new GoogleError("id_token_claims");
  }

  const { iss, aud, exp, sub, email, email_verified: emailVerified, name } = payload;
  const nowSeconds = Math.floor(Date.now() / 1000);

  if (iss !== ISSUER || aud !== clientId) {
    throw new GoogleError("id_token_claims");
  }
  if (typeof exp !== "number" || exp <= nowSeconds) {
    throw new GoogleError("id_token_claims");
  }
  if (emailVerified !== true) {
    throw new GoogleError("id_token_claims");
  }
  if (typeof sub !== "string" || sub === "") {
    throw new GoogleError("id_token_claims");
  }
  if (typeof email !== "string" || email === "") {
    throw new GoogleError("id_token_claims");
  }

  return {
    sub,
    email: email.toLowerCase(),
    name: typeof name === "string" && name !== "" ? name : null,
  };
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

/** Strict base64url decode — `atob` throws on anything malformed. */
function decodeBase64url(value: string): Uint8Array {
  const base64 = value.replaceAll("-", "+").replaceAll("_", "/");
  const padding = base64.length % 4 === 0 ? "" : "=".repeat(4 - (base64.length % 4));
  const binary = atob(base64 + padding);
  const bytes = new Uint8Array(binary.length);
  for (let index = 0; index < binary.length; index += 1) {
    bytes[index] = binary.charCodeAt(index);
  }
  return bytes;
}
