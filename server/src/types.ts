import { z } from "zod";

/** Public server config, served by `GET /api/v1/config` (see plans/05-server-api.md). */
export const ZConfigResponse = z.object({
  serverName: z.string(),
  apiVersion: z.literal("v1"),
  githubClientId: z.string(),
});

export type TConfigResponse = z.infer<typeof ZConfigResponse>;

// Domain schemas — the single source of truth for plans/02-data-model.md.

export const ZRole = z.enum(["owner", "admin", "user"]);

export type TRole = z.infer<typeof ZRole>;

export const ZFileType = z.enum([".env", ".dev.vars"]);

export type TFileType = z.infer<typeof ZFileType>;

export const ZEmail = z
  .string()
  .email()
  .transform((email) => email.toLowerCase());

export type TEmail = z.infer<typeof ZEmail>;

export const ZId = z.string().uuid();

export type TId = z.infer<typeof ZId>;

/**
 * GitHub username as `users.github_login` stores it. GitHub logins are
 * case-insensitive; input is lowercased and must be 1-39 chars of alphanumerics
 * and single hyphens, never starting or ending with a hyphen.
 */
export const ZGithubLogin = z
  .string()
  .regex(/^(?!.*--)[A-Za-z0-9](?:[A-Za-z0-9-]{0,37}[A-Za-z0-9])?$/, "invalid github login")
  .transform((login) => login.toLowerCase());

export type TGithubLogin = z.infer<typeof ZGithubLogin>;

export const ZEnvKey = z.string().regex(/^[A-Za-z_][A-Za-z0-9_]*$/, "invalid env key");

export type TEnvKey = z.infer<typeof ZEnvKey>;

export const ZEnvValue = z.string().max(64_000);

export type TEnvValue = z.infer<typeof ZEnvValue>;

/**
 * One env document's values. The 500-key cap from plans/02-data-model.md is
 * schema-enforced here (strictly stronger than enforcing it in the handler);
 * zod v4.6 has no `maxSize` on records, so it is a `refine` over the key count.
 */
export const ENV_MAP_MAX_KEYS = 500;

export const ZEnvMap = z
  .record(ZEnvKey, ZEnvValue)
  .refine((values) => Object.keys(values).length <= ENV_MAP_MAX_KEYS, {
    message: `must contain at most ${ENV_MAP_MAX_KEYS} keys`,
  });

export type TEnvMap = z.infer<typeof ZEnvMap>;

export const ZUser = z.object({
  id: ZId,
  // Null until a slot created from a GitHub login is claimed.
  email: ZEmail.nullable(),
  githubLogin: ZGithubLogin.nullable(),
  name: z.string().nullable(),
  role: ZRole,
  createdAt: z.number(),
  updatedAt: z.number(),
});

export type TUser = z.infer<typeof ZUser>;

export const ZProject = z.object({
  id: ZId,
  name: z.string().min(1).max(64),
  createdAt: z.number(),
  updatedAt: z.number(),
});

export type TProject = z.infer<typeof ZProject>;

export const ZApp = z.object({
  id: ZId,
  projectId: ZId,
  name: z.string().min(1).max(64),
  createdAt: z.number(),
  updatedAt: z.number(),
});

export type TApp = z.infer<typeof ZApp>;

export const ZEnvironment = z.object({
  id: ZId,
  projectId: ZId,
  name: z.string().regex(/^[a-z0-9][a-z0-9_-]{0,31}$/),
  fileType: ZFileType,
  createdAt: z.number(),
  updatedAt: z.number(),
});

export type TEnvironment = z.infer<typeof ZEnvironment>;

export const ZScope = z.object({
  id: ZId,
  userId: ZId,
  projectId: ZId,
  canRead: z.boolean(),
  canWrite: z.boolean(),
  appIds: z.array(ZId),
  createdAt: z.number(),
  updatedAt: z.number(),
});

export type TScope = z.infer<typeof ZScope>;
