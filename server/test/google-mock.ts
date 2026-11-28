import { vi } from "vitest";

/**
 * Google mock for OAuth integration tests (plans/12-server-testing.md): an
 * RS256 keypair generated per install, a canned token endpoint, and a JWKS
 * endpoint serving the public half.
 *
 * This version of `@cloudflare/vitest-pool-workers` no longer exports
 * `fetchMock` from `cloudflare:test`, so the mock replaces global `fetch`
 * through `vi.stubGlobal` instead. `uninstallGoogleMock` restores it.
 */

const TOKEN_ENDPOINT = "https://oauth2.googleapis.com/token";

const JWKS_URI = "https://www.googleapis.com/oauth2/v3/certs";

const ISSUER = "https://accounts.google.com";

const DEFAULT_CLIENT_ID = "test-client-id";

const DEFAULT_EXPIRES_IN_S = 3600;

/** Claims a test can put into the next minted ID token. */
export type TIdTokenClaims = {
  readonly sub: string;
  readonly email: string;
  readonly name?: string | null;
  /** Defaults to `true`; `false` must map to `OAUTH_FAILED`. */
  readonly emailVerified?: boolean;
  /** `exp` offset from now in seconds; negative makes the token expired. */
  readonly expiresInSeconds?: number;
  readonly issuer?: string;
  readonly audience?: string;
};

/** Controls the installed mock; all setters affect the next request only. */
export type TGoogleMock = {
  setIdTokenClaims(claims: TIdTokenClaims): void;
  /** Token endpoint answers non-2xx (default 400) — the `OAUTH_FAILED` path. */
  failTokenEndpoint(status?: number): void;
  restoreTokenEndpoint(): void;
  /** Signs the next token with a tampered signature — signature-refresh path. */
  corruptNextSignature(): void;
  /** Replaces the signing key; the next verify must refresh the cached JWKS. */
  rotateKeys(): Promise<void>;
  /** Raw form body of the last token-endpoint POST (verifier assertions). */
  lastTokenRequest(): string | null;
  /** Clears claims + failure flags; the keypair survives. */
  reset(): void;
};

type TKeyMaterial = {
  readonly kid: string;
  readonly privateKey: CryptoKey;
  readonly publicJwk: JsonWebKeyWithKid;
};

let keyMaterial: TKeyMaterial | null = null;

let claims: TIdTokenClaims = {
  sub: "google-sub-default",
  email: "nobody@test.dev",
  name: "Nobody",
  emailVerified: true,
};

let tokenEndpointFailure: number | null = null;

let corruptSignature = false;

let lastTokenBody: string | null = null;

let clientId = DEFAULT_CLIENT_ID;

let installed = false;

/**
 * Installs the Google mock over global `fetch`: token endpoint returns a signed
 * `id_token` for the configured claims, certs endpoint returns its JWKS.
 */
export async function installGoogleMock(
  options: { readonly clientId?: string } = {},
): Promise<TGoogleMock> {
  clientId = options.clientId ?? DEFAULT_CLIENT_ID;
  keyMaterial = await generateKeyMaterial();
  resetState();

  if (!installed) {
    vi.stubGlobal("fetch", googleFetch);
    installed = true;
  }

  return {
    setIdTokenClaims(next: TIdTokenClaims) {
      claims = next;
    },
    failTokenEndpoint(status = 400) {
      tokenEndpointFailure = status;
    },
    restoreTokenEndpoint() {
      tokenEndpointFailure = null;
    },
    corruptNextSignature() {
      corruptSignature = true;
    },
    async rotateKeys() {
      keyMaterial = await generateKeyMaterial();
    },
    lastTokenRequest() {
      return lastTokenBody;
    },
    reset() {
      resetState();
    },
  };
}

/** Restores the real global `fetch` (call from `afterAll`). */
export function uninstallGoogleMock(): void {
  if (installed) {
    vi.unstubAllGlobals();
    installed = false;
  }
}

/** Test-facing alias used when no mock object is at hand. */
export function resetGoogleMock(): void {
  resetState();
}

function resetState(): void {
  claims = {
    sub: "google-sub-default",
    email: "nobody@test.dev",
    name: "Nobody",
    emailVerified: true,
  };
  tokenEndpointFailure = null;
  corruptSignature = false;
  lastTokenBody = null;
}

async function generateKeyMaterial(): Promise<TKeyMaterial> {
  const algorithm: SubtleCryptoGenerateKeyAlgorithm = {
    name: "RSASSA-PKCS1-v1_5",
    modulusLength: 2048,
    publicExponent: new Uint8Array([1, 0, 1]),
    hash: "SHA-256",
  };
  const pair = await crypto.subtle.generateKey(algorithm, true, ["sign", "verify"]);
  if (!("privateKey" in pair)) {
    throw new Error("expected an RSA key pair");
  }

  const exported = await crypto.subtle.exportKey("jwk", pair.publicKey);
  if (!("kty" in exported)) {
    throw new Error("expected a JWK export");
  }

  const kid = encodeBase64url(crypto.getRandomValues(new Uint8Array(8)));
  return {
    kid,
    privateKey: pair.privateKey,
    publicJwk: { ...exported, kid, alg: "RS256", use: "sig" },
  };
}

async function googleFetch(input: RequestInfo | URL, init?: RequestInit): Promise<Response> {
  const url =
    typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;

  if (url === TOKEN_ENDPOINT) {
    lastTokenBody = typeof init?.body === "string" ? init.body : null;
    if (tokenEndpointFailure !== null) {
      return jsonResponse({ error: "invalid_grant" }, tokenEndpointFailure);
    }
    return jsonResponse(
      {
        access_token: "mock-access-token",
        expires_in: DEFAULT_EXPIRES_IN_S,
        id_token: await mintIdToken(),
        token_type: "Bearer",
      },
      200,
    );
  }

  if (url === JWKS_URI) {
    if (keyMaterial === null) {
      return jsonResponse({ error: "no key material" }, 500);
    }
    return jsonResponse({ keys: [keyMaterial.publicJwk] }, 200);
  }

  throw new Error(`unexpected outbound request in google mock: ${url}`);
}

async function mintIdToken(): Promise<string> {
  if (keyMaterial === null) {
    throw new Error("google mock is not installed");
  }

  const nowSeconds = Math.floor(Date.now() / 1000);
  const header = { alg: "RS256", typ: "JWT", kid: keyMaterial.kid };
  const payload: Record<string, unknown> = {
    iss: claims.issuer ?? ISSUER,
    aud: claims.audience ?? clientId,
    sub: claims.sub,
    email: claims.email,
    email_verified: claims.emailVerified ?? true,
    exp: nowSeconds + (claims.expiresInSeconds ?? DEFAULT_EXPIRES_IN_S),
    iat: nowSeconds,
  };
  if (claims.name !== undefined && claims.name !== null) {
    payload.name = claims.name;
  }

  const signingInput = `${encodeJsonSegment(header)}.${encodeJsonSegment(payload)}`;
  const signature = new Uint8Array(
    await crypto.subtle.sign(
      "RSASSA-PKCS1-v1_5",
      keyMaterial.privateKey,
      new TextEncoder().encode(signingInput),
    ),
  );
  const encoded = encodeBase64url(corruptSignature ? corrupt(signature) : signature);
  corruptSignature = false;
  return `${signingInput}.${encoded}`;
}

/** Flips one byte so the signature can never verify. */
function corrupt(signature: Uint8Array): Uint8Array {
  const copy = new Uint8Array(signature);
  const last = copy.length - 1;
  copy[last] = (copy[last] ?? 0) ^ 0xff;
  return copy;
}

function jsonResponse(body: unknown, status: number): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "content-type": "application/json" },
  });
}

function encodeJsonSegment(value: unknown): string {
  return encodeBase64url(new TextEncoder().encode(JSON.stringify(value)));
}

function encodeBase64url(bytes: Uint8Array): string {
  let binary = "";
  for (const byte of bytes) {
    binary += String.fromCharCode(byte);
  }
  return btoa(binary).replaceAll("+", "-").replaceAll("/", "_").replace(/=+$/, "");
}
