import { applyD1Migrations, env } from "cloudflare:test";
import { beforeAll, describe, expect, it } from "vitest";
import type { ChatRoom } from "../src/do/chat-room";
import type { TEnvSource, TWorkerEnv } from "../src/env";
import app from "../src/index";
import { bootstrap } from "../src/lib/boot";
import { ZErrorEnvelope } from "../src/lib/errors";

/**
 * Bindings the workers pool hands to tests. `TEST_MIGRATIONS` is injected by
 * `vitest.config.ts`; the interface merges into the global `Cloudflare.Env` that
 * `cloudflare:test`'s `env` is typed as (this file declares it for the whole
 * test program).
 */
declare global {
  namespace Cloudflare {
    interface Env {
      DB: D1Database;
      CHAT_ROOM: DurableObjectNamespace<ChatRoom>;
      TEST_MIGRATIONS: { name: string; queries: string[] }[];
    }
  }
}

/** Real D1 with every drizzle migration applied — plans/12-server-testing.md. */
beforeAll(async () => {
  await applyD1Migrations(env.DB, env.TEST_MIGRATIONS);
});

const MASTER_KEY = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=";

const BASE_ENV: TEnvSource = {
  COON_SERVER_NAME: "coon-boot-test",
  COON_OWNER_EMAIL: "owner@boot.test",
  COON_MASTER_KEY: MASTER_KEY,
  COON_GITHUB_CLIENT_ID: "test-client-id",
  COON_GITHUB_CLIENT_SECRET: "test-secret",
};

const INVALID_ENV: TEnvSource = { ...BASE_ENV, COON_MASTER_KEY: "not-base64" };

async function countRows(table: "server_meta" | "users"): Promise<number> {
  const row = await env.DB.prepare(`SELECT COUNT(*) AS count FROM ${table}`).first<{
    count: number;
  }>();
  return row?.count ?? 0;
}

async function serverMeta(): Promise<{ server_name: string; schema_version: number } | null> {
  return env.DB.prepare("SELECT server_name, schema_version FROM server_meta WHERE id = 1").first<{
    server_name: string;
    schema_version: number;
  }>();
}

async function owner(): Promise<{ email: string; role: string; github_id: string | null } | null> {
  return env.DB.prepare("SELECT email, role, github_id FROM users WHERE role = 'owner'").first<{
    email: string;
    role: string;
    github_id: string | null;
  }>();
}

describe("bootstrap", () => {
  // Runs first: an invalid secret must fail before any row is written.
  it("throws on an invalid env and writes no partial state", async () => {
    await expect(bootstrap(env.DB, INVALID_ENV)).rejects.toThrow(/COON_MASTER_KEY/);
    expect(await countRows("server_meta")).toBe(0);
    expect(await countRows("users")).toBe(0);
  });

  it("creates server_meta and the owner row on first boot", async () => {
    await expect(bootstrap(env.DB, BASE_ENV)).resolves.toEqual({ ownerCreated: true });

    expect(await serverMeta()).toEqual({ server_name: "coon-boot-test", schema_version: 2 });
    expect(await owner()).toEqual({
      email: "owner@boot.test",
      role: "owner",
      github_id: null,
    });
  });

  it("is idempotent: a second boot keeps one owner and one server_meta row", async () => {
    await expect(bootstrap(env.DB, BASE_ENV)).resolves.toEqual({ ownerCreated: false });
    expect(await countRows("server_meta")).toBe(1);
    expect(await countRows("users")).toBe(1);
  });

  it("keeps the original owner email when COON_OWNER_EMAIL changes", async () => {
    await expect(
      bootstrap(env.DB, { ...BASE_ENV, COON_OWNER_EMAIL: "other@boot.test" }),
    ).resolves.toEqual({ ownerCreated: false });

    expect(await countRows("users")).toBe(1);
    expect((await owner())?.email).toBe("owner@boot.test");
  });

  it("keeps the first-boot server name when COON_SERVER_NAME changes", async () => {
    await bootstrap(env.DB, { ...BASE_ENV, COON_SERVER_NAME: "renamed" });
    expect((await serverMeta())?.server_name).toBe("coon-boot-test");
  });

  it("first request via the boot guard returns the 500 envelope on an invalid env", async () => {
    const invalidBinding: TWorkerEnv = { ...INVALID_ENV, DB: env.DB, CHAT_ROOM: env.CHAT_ROOM };
    const response = await app.request("/health", {}, invalidBinding);

    expect(response.status).toBe(500);
    expect(ZErrorEnvelope.parse(await response.json())).toEqual({
      error: { code: "SERVER_ERROR", message: "server failed to start" },
    });
    // Env is validated before any write, so the failed boot changed nothing.
    expect(await countRows("server_meta")).toBe(1);
    expect(await countRows("users")).toBe(1);
  });
});
