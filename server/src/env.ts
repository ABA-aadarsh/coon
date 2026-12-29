import { z } from "zod";
import type { ChatRoom } from "./do/chat-room";

/** Canonical base64 of exactly 32 bytes (AES-256 key): 44 chars, one `=` pad. */
const MASTER_KEY_PATTERN = /^[A-Za-z0-9+/]{43}=$/;

const MASTER_KEY_MESSAGE = "must be base64 of exactly 32 bytes";

/**
 * Local minimal email shape (`local@domain.tld`). `ZEmail` — the real schema,
 * with the lowercase transform — lands in `src/types.ts` in wave 2; env must not
 * import it yet, so the rule is duplicated here for boot-time validation only.
 */
const EMAIL_PATTERN = /^[^\s@]+@[^\s@]+\.[^\s@]+$/;

const EMAIL_MESSAGE = "must be an email address";

function isBase64Of32Bytes(value: string): boolean {
  if (!MASTER_KEY_PATTERN.test(value)) {
    return false;
  }
  try {
    return atob(value).length === 32;
  } catch {
    return false;
  }
}

/**
 * Worker env contract (plans/00-architecture.md secrets table). Validation runs
 * at boot and on every request through `getEnv`, so a misconfigured worker never
 * serves. Failures carry field paths and rule text only — never the values.
 */
export const ZServerEnv = z.object({
  COON_SERVER_NAME: z.string().min(1).default("coon"),
  COON_OWNER_EMAIL: z
    .string()
    .regex(EMAIL_PATTERN, EMAIL_MESSAGE)
    .transform((email) => email.toLowerCase()),
  COON_MASTER_KEY: z.string().refine(isBase64Of32Bytes, { message: MASTER_KEY_MESSAGE }),
  COON_GITHUB_CLIENT_ID: z.string().trim().min(1),
  COON_GITHUB_CLIENT_SECRET: z.string().trim().min(1),
  /**
   * Deployment tier. `wrangler.toml` [vars] sets "development" locally and
   * "production" at deploy; the e2e token guard in `middleware/auth.ts` reads it.
   */
  ENVIRONMENT: z.string().default("development"),
  /**
   * Test-only e2e bypass token (plans/13-cli-testing.md). The harness seeds a
   * session row for this exact token and presents it like any other bearer
   * credential. Never set it in production — `authMiddleware` rejects it there
   * even when the row exists. No validation beyond "optional string".
   */
  COON_E2E_ALLOW_TOKEN: z.string().optional(),
});

/** Validated worker env — every required secret present and well-formed. */
export type TServerEnv = z.infer<typeof ZServerEnv>;

/** Shape of the raw bindings as the runtime hands them over (all optional). */
export const ZEnvSource = ZServerEnv.partial();

export type TEnvSource = z.infer<typeof ZEnvSource>;

/** Bindings available on `c.env` (secrets/vars plus the D1 database). */
export type TWorkerEnv = TEnvSource & {
  readonly DB: D1Database;
  readonly CHAT_ROOM: DurableObjectNamespace<ChatRoom>;
};

/**
 * Parses and validates the worker env. Throws when anything is missing or
 * malformed, so boot/requests fail fast instead of running half-configured.
 * Messages carry field paths and rule text only — never the values.
 */
export function getEnv(c: { readonly env: TEnvSource }): TServerEnv {
  const parsed = ZServerEnv.safeParse(c.env);
  if (!parsed.success) {
    const problems = parsed.error.issues.map(
      (issue) => `${issue.path.join(".") || "<env>"}: ${issue.message}`,
    );
    throw new Error(`invalid worker environment — ${problems.join("; ")}`);
  }
  return parsed.data;
}
