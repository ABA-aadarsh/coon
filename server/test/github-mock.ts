import { vi } from "vitest";

/**
 * GitHub mock for OAuth integration tests (plans/12-server-testing.md): a canned
 * token endpoint, plus the `/user` and `/user/emails` API calls the server makes
 * after the exchange.
 *
 * The mock replaces global `fetch` through `vi.stubGlobal` (this version of
 * `@cloudflare/vitest-pool-workers` no longer exports `fetchMock`).
 * `uninstallGitHubMock` restores it.
 */

const TOKEN_ENDPOINT = "https://github.com/login/oauth/access_token";

const USER_ENDPOINT = "https://api.github.com/user";

const EMAILS_ENDPOINT = "https://api.github.com/user/emails";

/** Identity a test can hand to the next login attempt. */
export type TIdentityFixture = {
  /** GitHub's numeric account id. Defaults to 1001. */
  readonly id?: number;
  readonly login?: string;
  readonly email?: string;
  readonly name?: string | null;
  /** Defaults to `true`; `false` must map to `OAUTH_FAILED`. */
  readonly emailVerified?: boolean;
  /** Defaults to `true`; `false` leaves no primary address at all. */
  readonly emailPrimary?: boolean;
};

/** Controls the installed mock; all setters affect the next request only. */
export type TGitHubMock = {
  setIdentity(identity: TIdentityFixture): void;
  /** Token endpoint answers non-2xx (default 400) — the `OAUTH_FAILED` path. */
  failTokenEndpoint(status?: number): void;
  restoreTokenEndpoint(): void;
  /** `/user` answers non-2xx — the identity-lookup failure path. */
  failUserEndpoint(status?: number): void;
  restoreUserEndpoint(): void;
  /** `/user/emails` answers non-2xx — the email-lookup failure path. */
  failEmailsEndpoint(status?: number): void;
  restoreEmailsEndpoint(): void;
  /** Raw form body of the last token-endpoint POST (verifier assertions). */
  lastTokenRequest(): string | null;
  /** Clears identity + failure flags. */
  reset(): void;
};

const DEFAULT_IDENTITY: Required<Omit<TIdentityFixture, "name">> & { readonly name: string } = {
  id: 1001,
  login: "octocat",
  email: "nobody@test.dev",
  name: "Nobody",
  emailVerified: true,
  emailPrimary: true,
};

let identity: TIdentityFixture = { ...DEFAULT_IDENTITY };

let tokenEndpointFailure: number | null = null;

let userEndpointFailure: number | null = null;

let emailsEndpointFailure: number | null = null;

let lastTokenBody: string | null = null;

let installed = false;

/** Installs the GitHub mock over global `fetch`. */
export function installGitHubMock(): Promise<TGitHubMock> {
  resetState();

  if (!installed) {
    vi.stubGlobal("fetch", githubFetch);
    installed = true;
  }

  return Promise.resolve({
    setIdentity(next: TIdentityFixture) {
      identity = { ...DEFAULT_IDENTITY, ...next };
    },
    failTokenEndpoint(status = 400) {
      tokenEndpointFailure = status;
    },
    restoreTokenEndpoint() {
      tokenEndpointFailure = null;
    },
    failUserEndpoint(status = 500) {
      userEndpointFailure = status;
    },
    restoreUserEndpoint() {
      userEndpointFailure = null;
    },
    failEmailsEndpoint(status = 500) {
      emailsEndpointFailure = status;
    },
    restoreEmailsEndpoint() {
      emailsEndpointFailure = null;
    },
    lastTokenRequest() {
      return lastTokenBody;
    },
    reset() {
      resetState();
    },
  });
}

/** Restores the real global `fetch` (call from `afterAll`). */
export function uninstallGitHubMock(): void {
  if (installed) {
    vi.unstubAllGlobals();
    installed = false;
  }
}

/** Test-facing alias used when no mock object is at hand. */
export function resetGitHubMock(): void {
  resetState();
}

function resetState(): void {
  identity = { ...DEFAULT_IDENTITY };
  tokenEndpointFailure = null;
  userEndpointFailure = null;
  emailsEndpointFailure = null;
  lastTokenBody = null;
}

async function githubFetch(input: RequestInfo | URL, init?: RequestInit): Promise<Response> {
  const url =
    typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;

  if (url === TOKEN_ENDPOINT) {
    lastTokenBody = typeof init?.body === "string" ? init.body : null;
    if (tokenEndpointFailure !== null) {
      return jsonResponse({ error: "bad_verification_code" }, tokenEndpointFailure);
    }
    return jsonResponse(
      {
        access_token: "mock-access-token",
        token_type: "bearer",
        scope: "read:user,user:email",
      },
      200,
    );
  }

  if (url === USER_ENDPOINT) {
    if (userEndpointFailure !== null) {
      return jsonResponse({ message: "boom" }, userEndpointFailure);
    }
    return jsonResponse(
      {
        id: identity.id,
        login: identity.login,
        name: identity.name ?? null,
        type: "User",
      },
      200,
    );
  }

  if (url === EMAILS_ENDPOINT) {
    if (emailsEndpointFailure !== null) {
      return jsonResponse({ message: "boom" }, emailsEndpointFailure);
    }
    const emails: unknown[] = [];
    if (identity.emailPrimary ?? true) {
      emails.push({
        email: identity.email,
        primary: true,
        verified: identity.emailVerified ?? true,
        visibility: "private",
      });
    }
    emails.push({
      email: "secondary@test.dev",
      primary: false,
      verified: true,
      visibility: "public",
    });
    return jsonResponse(emails, 200);
  }

  throw new Error(`unexpected outbound request in github mock: ${url}`);
}

function jsonResponse(body: unknown, status: number): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "content-type": "application/json" },
  });
}
