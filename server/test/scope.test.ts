import { applyD1Migrations, env } from "cloudflare:test";
import { beforeAll, describe, expect, it } from "vitest";
import { getClient } from "../src/db/client";
import { scopeApps, scopes } from "../src/db/schema";
import { canRead, canWrite } from "../src/lib/scope";
import type { TUser } from "../src/types";

/**
 * Permission matrix from plans/04-auth.md, exercised on a real D1 schema.
 * `scopes.can_read` / `can_write` are integer-mode booleans, so these tests also
 * prove the Drizzle row mapping gives real booleans to `scope.ts`.
 */
beforeAll(async () => {
  await applyD1Migrations(env.DB, env.TEST_MIGRATIONS);
});

const db = getClient(env.DB);

function makeUser(role: TUser["role"], id: string = crypto.randomUUID()): TUser {
  return {
    id,
    email: `${id}@scope.test`,
    githubLogin: null,
    name: null,
    role,
    createdAt: 0,
    updatedAt: 0,
  };
}

async function setScope(
  userId: string,
  projectId: string,
  canReadValue: boolean,
  canWriteValue: boolean,
  appIds: readonly string[] = [],
): Promise<void> {
  const id = crypto.randomUUID();
  const now = Date.now();
  await db.insert(scopes).values({
    id,
    userId,
    projectId,
    canRead: canReadValue,
    canWrite: canWriteValue,
    createdAt: now,
    updatedAt: now,
  });
  if (appIds.length > 0) {
    await db.insert(scopeApps).values(appIds.map((appId) => ({ scopeId: id, appId })));
  }
}

describe("scope resolution", () => {
  it("denies a user with no scope row", async () => {
    const user = makeUser("user");
    const projectId = crypto.randomUUID();
    const appId = crypto.randomUUID();

    expect(await canRead(db, user, projectId, appId)).toBe(false);
    expect(await canWrite(db, user, projectId, appId)).toBe(false);
  });

  it("grants the whole project when the scope has no per-app rows", async () => {
    const user = makeUser("user");
    const projectId = crypto.randomUUID();
    // An app id that appears in no list at all — future apps are covered too.
    const futureAppId = crypto.randomUUID();
    await setScope(user.id, projectId, true, true);

    expect(await canRead(db, user, projectId, futureAppId)).toBe(true);
    expect(await canWrite(db, user, projectId, futureAppId)).toBe(true);
  });

  it("limits a per-app scope to the listed app ids", async () => {
    const user = makeUser("user");
    const projectId = crypto.randomUUID();
    const listedAppId = crypto.randomUUID();
    const otherAppId = crypto.randomUUID();
    await setScope(user.id, projectId, true, true, [listedAppId]);

    expect(await canRead(db, user, projectId, listedAppId)).toBe(true);
    expect(await canWrite(db, user, projectId, listedAppId)).toBe(true);
    expect(await canRead(db, user, projectId, otherAppId)).toBe(false);
    expect(await canWrite(db, user, projectId, otherAppId)).toBe(false);
  });

  it("keeps read and write independent: read-only scope", async () => {
    const user = makeUser("user");
    const projectId = crypto.randomUUID();
    const appId = crypto.randomUUID();
    await setScope(user.id, projectId, true, false);

    expect(await canRead(db, user, projectId, appId)).toBe(true);
    expect(await canWrite(db, user, projectId, appId)).toBe(false);
  });

  it("keeps read and write independent: write-only scope", async () => {
    const user = makeUser("user");
    const projectId = crypto.randomUUID();
    const appId = crypto.randomUUID();
    await setScope(user.id, projectId, false, true);

    expect(await canRead(db, user, projectId, appId)).toBe(false);
    expect(await canWrite(db, user, projectId, appId)).toBe(true);
  });

  it("does not let one project's scope leak into another project", async () => {
    const user = makeUser("user");
    const scopedProjectId = crypto.randomUUID();
    const otherProjectId = crypto.randomUUID();
    const appId = crypto.randomUUID();
    await setScope(user.id, scopedProjectId, true, true);

    expect(await canRead(db, user, otherProjectId, appId)).toBe(false);
    expect(await canWrite(db, user, otherProjectId, appId)).toBe(false);
  });

  it("bypasses scopes for admins", async () => {
    const admin = makeUser("admin");

    expect(await canRead(db, admin, crypto.randomUUID(), crypto.randomUUID())).toBe(true);
    expect(await canWrite(db, admin, crypto.randomUUID(), crypto.randomUUID())).toBe(true);
  });

  it("bypasses scopes for the owner", async () => {
    const owner = makeUser("owner");

    expect(await canRead(db, owner, crypto.randomUUID(), crypto.randomUUID())).toBe(true);
    expect(await canWrite(db, owner, crypto.randomUUID(), crypto.randomUUID())).toBe(true);
  });
});
