import { relations } from "drizzle-orm";
import { index, integer, sqliteTable, text, uniqueIndex } from "drizzle-orm/sqlite-core";

/**
 * D1 (SQLite) schema — single source of truth for plans/02-data-model.md.
 *
 * Conventions: ids are UUID v4 TEXT, timestamps are INTEGER ms epoch, booleans
 * are INTEGER 0/1, columns snake_case, TS fields camelCase, roles/file types are
 * string literal unions (never TS `enum`). D1 does not enforce foreign keys, so
 * cascade rules are applied in the app layer; `relations()` below only exists to
 * type joins — it never creates constraints.
 */

export const users = sqliteTable("users", {
  id: text("id").primaryKey(),
  // NULL only for a slot created from a GitHub login and not yet claimed; the
  // first successful login fills it from the primary verified GitHub email.
  email: text("email").unique(),
  // Slot key when an admin creates the slot from a GitHub username (lowercased).
  githubLogin: text("github_login").unique(),
  // NULL = slot not yet claimed; first successful login binds the GitHub id.
  githubId: text("github_id").unique(),
  name: text("name"),
  role: text("role", { enum: ["owner", "admin", "user"] }).notNull(),
  createdAt: integer("created_at").notNull(),
  updatedAt: integer("updated_at").notNull(),
});

export const sessions = sqliteTable(
  "sessions",
  {
    tokenHash: text("token_hash").primaryKey(),
    userId: text("user_id").notNull(),
    createdAt: integer("created_at").notNull(),
    expiresAt: integer("expires_at").notNull(),
  },
  (table) => [
    index("sessions_user_id_idx").on(table.userId),
    index("sessions_expires_at_idx").on(table.expiresAt),
  ],
);

export const projects = sqliteTable("projects", {
  id: text("id").primaryKey(),
  name: text("name").notNull().unique(),
  createdBy: text("created_by").notNull(),
  createdAt: integer("created_at").notNull(),
  updatedAt: integer("updated_at").notNull(),
});

export const apps = sqliteTable(
  "apps",
  {
    id: text("id").primaryKey(),
    projectId: text("project_id").notNull(),
    name: text("name").notNull(),
    createdAt: integer("created_at").notNull(),
    updatedAt: integer("updated_at").notNull(),
  },
  (table) => [uniqueIndex("apps_project_id_name_unique").on(table.projectId, table.name)],
);

export const environments = sqliteTable(
  "environments",
  {
    id: text("id").primaryKey(),
    projectId: text("project_id").notNull(),
    name: text("name").notNull(),
    fileType: text("file_type", { enum: [".env", ".dev.vars"] }).notNull(),
    createdAt: integer("created_at").notNull(),
    updatedAt: integer("updated_at").notNull(),
  },
  (table) => [uniqueIndex("environments_project_id_name_unique").on(table.projectId, table.name)],
);

/** One row per (app, environment); the encrypted values live in `blob`. */
export const envDocs = sqliteTable(
  "env_docs",
  {
    id: text("id").primaryKey(),
    appId: text("app_id").notNull(),
    environmentId: text("environment_id").notNull(),
    revision: integer("revision").notNull(),
    // Encrypted payload (`c1.<iv>.<ciphertext>`), NULL until first write.
    blob: text("blob"),
    keyId: text("key_id"),
    updatedAt: integer("updated_at").notNull(),
    updatedBy: text("updated_by"),
  },
  (table) => [
    uniqueIndex("env_docs_app_id_environment_id_unique").on(table.appId, table.environmentId),
  ],
);

export const scopes = sqliteTable(
  "scopes",
  {
    id: text("id").primaryKey(),
    userId: text("user_id").notNull(),
    projectId: text("project_id").notNull(),
    canRead: integer("can_read", { mode: "boolean" }).notNull(),
    canWrite: integer("can_write", { mode: "boolean" }).notNull(),
    createdAt: integer("created_at").notNull(),
    updatedAt: integer("updated_at").notNull(),
  },
  (table) => [uniqueIndex("scopes_user_id_project_id_unique").on(table.userId, table.projectId)],
);

/** Per-app ACL for a scope. Empty set = the whole project (current + future apps). */
export const scopeApps = sqliteTable(
  "scope_apps",
  {
    scopeId: text("scope_id").notNull(),
    appId: text("app_id").notNull(),
  },
  (table) => [uniqueIndex("scope_apps_scope_id_app_id_unique").on(table.scopeId, table.appId)],
);

export const auditLog = sqliteTable(
  "audit_log",
  {
    id: text("id").primaryKey(),
    at: integer("at").notNull(),
    actorId: text("actor_id").notNull(),
    action: text("action").notNull(),
    projectId: text("project_id"),
    appId: text("app_id"),
    environmentId: text("environment_id"),
    meta: text("meta"),
    ip: text("ip"),
    userAgent: text("user_agent"),
  },
  (table) => [index("audit_log_at_idx").on(table.at)],
);

export const oauthChallenges = sqliteTable("oauth_challenges", {
  state: text("state").primaryKey(),
  codeChallenge: text("code_challenge").notNull(),
  // NULL for the CLI flow (verifier never leaves the client); set for the web flow.
  codeVerifier: text("code_verifier"),
  // Redirect registered with GitHub for this attempt. CLI logins use a loopback
  // URL on an ephemeral port, so the exchange must reuse the stored value.
  redirectUri: text("redirect_uri").notNull(),
  createdAt: integer("created_at").notNull(),
  expiresAt: integer("expires_at").notNull(),
});

export const rateLimits = sqliteTable("rate_limits", {
  bucket: text("bucket").primaryKey(),
  count: integer("count").notNull(),
  windowStart: integer("window_start").notNull(),
});

/** Single row, pk `1`, written at boot; `schema_version` is bumped with migrations. */
export const serverMeta = sqliteTable("server_meta", {
  id: integer("id").primaryKey(),
  serverName: text("server_name").notNull(),
  schemaVersion: integer("schema_version").notNull(),
  createdAt: integer("created_at").notNull(),
});

/**
 * Ephemeral chat room control metadata (design section 7.3). No message,
 * ciphertext, key or ticket tables exist — only room lifecycle rows.
 */
export const chatRooms = sqliteTable(
  "chat_rooms",
  {
    id: text("id").primaryKey(),
    creatorId: text("creator_id").notNull(),
    status: text("status", { enum: ["active", "closing"] }).notNull(),
    createdAt: integer("created_at").notNull(),
    expiresAt: integer("expires_at").notNull(),
  },
  (table) => [
    index("chat_rooms_status_expires_at_idx").on(table.status, table.expiresAt),
    index("chat_rooms_expires_at_idx").on(table.expiresAt),
    index("chat_rooms_creator_id_idx").on(table.creatorId),
  ],
);

/** Roster rows for a chat room; the creator has a row too (no role column). */
export const chatRoomMembers = sqliteTable(
  "chat_room_members",
  {
    roomId: text("room_id").notNull(),
    userId: text("user_id").notNull(),
    addedBy: text("added_by").notNull(),
    addedAt: integer("added_at").notNull(),
  },
  (table) => [
    uniqueIndex("chat_room_members_room_id_user_id_unique").on(table.roomId, table.userId),
    index("chat_room_members_user_id_room_id_idx").on(table.userId, table.roomId),
  ],
);

// Relations are typing/joins only — D1 never enforces them (plans/02-data-model.md).
export const usersRelations = relations(users, ({ many }) => ({
  sessions: many(sessions),
  scopes: many(scopes),
}));

export const sessionsRelations = relations(sessions, ({ one }) => ({
  user: one(users, { fields: [sessions.userId], references: [users.id] }),
}));

export const projectsRelations = relations(projects, ({ many }) => ({
  apps: many(apps),
  environments: many(environments),
  scopes: many(scopes),
}));

export const appsRelations = relations(apps, ({ one, many }) => ({
  project: one(projects, { fields: [apps.projectId], references: [projects.id] }),
  envDocs: many(envDocs),
  scopeApps: many(scopeApps),
}));

export const environmentsRelations = relations(environments, ({ one, many }) => ({
  project: one(projects, { fields: [environments.projectId], references: [projects.id] }),
  envDocs: many(envDocs),
}));

export const envDocsRelations = relations(envDocs, ({ one }) => ({
  app: one(apps, { fields: [envDocs.appId], references: [apps.id] }),
  environment: one(environments, {
    fields: [envDocs.environmentId],
    references: [environments.id],
  }),
}));

export const scopesRelations = relations(scopes, ({ one, many }) => ({
  user: one(users, { fields: [scopes.userId], references: [users.id] }),
  project: one(projects, { fields: [scopes.projectId], references: [projects.id] }),
  scopeApps: many(scopeApps),
}));

export const scopeAppsRelations = relations(scopeApps, ({ one }) => ({
  scope: one(scopes, { fields: [scopeApps.scopeId], references: [scopes.id] }),
  app: one(apps, { fields: [scopeApps.appId], references: [apps.id] }),
}));
