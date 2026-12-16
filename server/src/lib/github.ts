/**
 * GitHub OAuth: authorization-code exchange plus identity lookup
 * (plans/04-auth.md). `fetch` only — no SDK.
 *
 * GitHub is not an OpenID Connect provider, so the token endpoint returns an
 * access token rather than a signed identity token. The token is used for
 * exactly two API calls (`/user` and `/user/emails`) and then discarded; it is
 * never stored, logged or embedded in an error. Every failure is a
 * `GitHubError` whose `reason` the route maps to `OAUTH_FAILED`
 * (plans/05-server-api.md).
 */

const TOKEN_ENDPOINT = "https://github.com/login/oauth/access_token";

const USER_ENDPOINT = "https://api.github.com/user";

const EMAILS_ENDPOINT = "https://api.github.com/user/emails";

/** GitHub asks API clients to identify themselves; no secret material. */
const USER_AGENT = "coon-server";

const API_ACCEPT = "application/vnd.github+json";

/** The fields of the validated worker env this module needs (subset of `TServerEnv`). */
export type TGitHubConfig = {
  readonly COON_GITHUB_CLIENT_ID: string;
  readonly COON_GITHUB_CLIENT_SECRET: string;
};

/**
 * Identity resolved from a GitHub access token. `id` is GitHub's numeric account
 * id rendered as a string — stable across renames, which is why the slot binds
 * it. `login` and `email` are lowercased.
 */
export type TGitHubIdentity = {
  readonly id: string;
  readonly login: string;
  readonly email: string;
  readonly name: string | null;
};

export type TGitHubErrorReason =
  | "token_exchange_failed"
  | "user_fetch_failed"
  | "emails_fetch_failed"
  | "email_missing"
  | "email_unverified";

/** Typed GitHub failure — `reason` never carries token material. */
export class GitHubError extends Error {
  readonly reason: TGitHubErrorReason;

  constructor(reason: TGitHubErrorReason) {
    super(reason);
    this.name = "GitHubError";
    this.reason = reason;
  }
}

/**
 * Exchanges an authorization `code` at GitHub's token endpoint and returns the
 * access token. The caller passes it to `fetchIdentity` immediately.
 */
export async function exchangeCode(
  code: string,
  redirectUri: string,
  codeVerifier: string | null,
  config: TGitHubConfig,
): Promise<string> {
  const form = new URLSearchParams({
    client_id: config.COON_GITHUB_CLIENT_ID,
    client_secret: config.COON_GITHUB_CLIENT_SECRET,
    code,
    redirect_uri: redirectUri,
  });
  if (codeVerifier !== null) {
    form.set("code_verifier", codeVerifier);
  }

  const response = await postToken(form.toString());
  if (!response.ok) {
    throw new GitHubError("token_exchange_failed");
  }

  let payload: unknown;
  try {
    payload = await response.json();
  } catch {
    throw new GitHubError("token_exchange_failed");
  }

  // GitHub answers `200 { error, error_description }` for a rejected code, so
  // the presence of `access_token` is the real success test.
  if (
    !isRecord(payload) ||
    typeof payload.access_token !== "string" ||
    payload.access_token === ""
  ) {
    throw new GitHubError("token_exchange_failed");
  }
  return payload.access_token;
}

/**
 * Resolves the account behind an access token. Requires a primary, verified
 * email: an unverified or missing address can never claim a slot
 * (plans/04-auth.md).
 */
export async function fetchIdentity(accessToken: string): Promise<TGitHubIdentity> {
  const profile = await apiGet(USER_ENDPOINT, accessToken, "user_fetch_failed");
  if (!isRecord(profile)) {
    throw new GitHubError("user_fetch_failed");
  }

  const { id, login, name } = profile;
  if (typeof id !== "number" || !Number.isInteger(id) || id <= 0) {
    throw new GitHubError("user_fetch_failed");
  }
  if (typeof login !== "string" || login === "") {
    throw new GitHubError("user_fetch_failed");
  }

  const emails = await apiGet(EMAILS_ENDPOINT, accessToken, "emails_fetch_failed");
  if (!Array.isArray(emails)) {
    throw new GitHubError("emails_fetch_failed");
  }

  const primary = emails.find(
    (entry): entry is { email: string; primary: boolean; verified: boolean } =>
      isRecord(entry) &&
      entry.primary === true &&
      typeof entry.email === "string" &&
      entry.email !== "" &&
      typeof entry.verified === "boolean",
  );
  if (primary === undefined) {
    throw new GitHubError("email_missing");
  }
  if (!primary.verified) {
    throw new GitHubError("email_unverified");
  }

  return {
    id: String(id),
    login: login.toLowerCase(),
    email: primary.email.toLowerCase(),
    name: typeof name === "string" && name.trim() !== "" ? name : null,
  };
}

/** POSTs the token-endpoint form; network failures become `GitHubError`. */
async function postToken(form: string): Promise<Response> {
  try {
    return await fetch(TOKEN_ENDPOINT, {
      method: "POST",
      headers: {
        accept: API_ACCEPT,
        "content-type": "application/x-www-form-urlencoded",
        "user-agent": USER_AGENT,
      },
      body: form,
    });
  } catch {
    throw new GitHubError("token_exchange_failed");
  }
}

/** Authenticated GET against the GitHub API; transport failures are typed. */
async function apiGet(
  url: string,
  accessToken: string,
  failure: TGitHubErrorReason,
): Promise<unknown> {
  let response: Response;
  try {
    response = await fetch(url, {
      headers: {
        accept: API_ACCEPT,
        authorization: `Bearer ${accessToken}`,
        "user-agent": USER_AGENT,
      },
    });
  } catch {
    throw new GitHubError(failure);
  }

  if (!response.ok) {
    throw new GitHubError(failure);
  }

  try {
    return await response.json();
  } catch {
    throw new GitHubError(failure);
  }
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}
