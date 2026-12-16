import { fileURLToPath } from "node:url";
import { cloudflareTest, readD1Migrations } from "@cloudflare/vitest-pool-workers";
import { defineConfig } from "vitest/config";

/** Test secrets: fixed, in-repo values only — real `COON_*` never reach CI. */
const TEST_BINDINGS: Record<string, string> = {
  COON_OWNER_EMAIL: "owner@test.dev",
  // base64 of the 32 ASCII bytes "0123456789abcdef0123456789abcdef"
  COON_MASTER_KEY: "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=",
  COON_GITHUB_CLIENT_ID: "test-client-id",
  COON_GITHUB_CLIENT_SECRET: "test-secret",
};

/** Drizzle migrations, read here in Node and passed into the worker as a binding. */
const MIGRATIONS_DIR = fileURLToPath(new URL("./src/db/migrations", import.meta.url));

export default defineConfig(async () => {
  const migrations = await readD1Migrations(MIGRATIONS_DIR);

  return {
    plugins: [
      cloudflareTest({
        wrangler: { configPath: "./wrangler.toml" },
        miniflare: {
          // `TEST_MIGRATIONS` is applied per test file with `applyD1Migrations`
          // (`cloudflare:test`) in `beforeAll` — see plans/12-server-testing.md.
          bindings: { ...TEST_BINDINGS, TEST_MIGRATIONS: migrations },
        },
      }),
    ],
    test: {
      coverage: {
        // CI runs plain `npm test` and expects the coverage gate in it (plans/15-ci.md).
        enabled: true,
        // The Workers runtime has no `node:inspector`, so v8 coverage is not
        // available inside the workers pool; istanbul is the supported provider.
        provider: "istanbul",
        include: ["src/**/*.ts"],
        thresholds: {
          lines: 80,
          "src/lib/crypto.ts": { lines: 100, functions: 100 },
          "src/lib/scope.ts": { lines: 100, functions: 100 },
          "src/lib/sessions.ts": { lines: 100, functions: 100 },
        },
      },
    },
  };
});
