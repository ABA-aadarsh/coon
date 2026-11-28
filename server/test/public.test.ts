import { applyD1Migrations, env, SELF } from "cloudflare:test";
import { beforeAll, describe, expect, it } from "vitest";
import { ZErrorEnvelope } from "../src/lib/errors";
import { ZConfigResponse } from "../src/types";

const CLIENT_SECRET = "test-secret";
const BASE = "https://coon.test";

// The real D1 schema must exist before the first request, because that request
// runs the boot guard (owner + server_meta writes). `Cloudflare.Env` with the
// `DB`/`TEST_MIGRATIONS` bindings is declared in test/bootstrap.test.ts.
beforeAll(async () => {
  await applyD1Migrations(env.DB, env.TEST_MIGRATIONS);
});

async function expectNotFoundEnvelope(path: string): Promise<void> {
  const response = await SELF.fetch(`${BASE}${path}`);
  expect(response.status).toBe(404);
  const body: unknown = await response.json();
  expect(ZErrorEnvelope.parse(body)).toEqual({
    error: { code: "NOT_FOUND", message: expect.any(String) },
  });
}

describe("public routes", () => {
  it("GET /health returns 200 { ok: true }", async () => {
    const response = await SELF.fetch(`${BASE}/health`);
    expect(response.status).toBe(200);
    expect(await response.json()).toEqual({ ok: true });
  });

  it("GET /api/v1/config returns the public config and never the client secret", async () => {
    const response = await SELF.fetch(`${BASE}/api/v1/config`);
    expect(response.status).toBe(200);

    const raw = await response.text();
    expect(raw).not.toContain(CLIENT_SECRET);
    expect(raw).not.toContain("COON_MASTER_KEY");
    expect(JSON.parse(raw)).toEqual({
      serverName: "coon",
      apiVersion: "v1",
      googleClientId: "test-client-id",
    });
  });

  it("unknown route returns the JSON 404 envelope", async () => {
    await expectNotFoundEnvelope("/api/v1/nope");
    await expectNotFoundEnvelope("/nope");
  });

  it("boots on the first request, persists the owner row, then keeps serving", async () => {
    // The boot guard runs once per isolate; this file's first request already
    // triggered it, so the owner row must exist in the real D1 database.
    const owner = await env.DB.prepare(
      "SELECT email, role, google_sub FROM users WHERE role = 'owner'",
    ).first<{ email: string; role: string; google_sub: string | null }>();
    expect(owner).toEqual({ email: "owner@test.dev", role: "owner", google_sub: null });

    const meta = await env.DB.prepare("SELECT server_name FROM server_meta WHERE id = 1").first<{
      server_name: string;
    }>();
    expect(meta?.server_name).toBe("coon");

    // Later requests skip bootstrap and still serve.
    expect((await SELF.fetch(`${BASE}/health`)).status).toBe(200);
  });

  it("GET /api/v1/config serves the name recorded in server_meta, not the live env", async () => {
    // The name is fixed at first boot (plans/02-data-model.md Bootstrap #2,
    // plans/16-release.md). The env var still says "coon"; the stored row wins.
    await env.DB.prepare("UPDATE server_meta SET server_name = ? WHERE id = 1")
      .bind("renamed-server")
      .run();
    try {
      const renamed = await SELF.fetch(`${BASE}/api/v1/config`);
      expect(renamed.status).toBe(200);
      expect(ZConfigResponse.parse(await renamed.json()).serverName).toBe("renamed-server");
    } finally {
      await env.DB.prepare("UPDATE server_meta SET server_name = ? WHERE id = 1")
        .bind("coon")
        .run();
    }

    // A second request still boots idempotently and keeps the fixed name.
    const after = await SELF.fetch(`${BASE}/api/v1/config`);
    expect(ZConfigResponse.parse(await after.json()).serverName).toBe("coon");
  });

  it("rejects trailing slashes with the same 404 envelope", async () => {
    await expectNotFoundEnvelope("/health/");
    await expectNotFoundEnvelope("/api/v1/config/");
  });
});
