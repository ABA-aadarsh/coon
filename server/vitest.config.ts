import { cloudflareTest } from "@cloudflare/vitest-pool-workers";
import { defineConfig } from "vitest/config";

/** Test secrets: fixed, in-repo values only — real `COON_*` never reach CI. */
const TEST_BINDINGS: Record<string, string> = {
  COON_OWNER_EMAIL: "owner@test.dev",
  // base64 of the 32 ASCII bytes "0123456789abcdef0123456789abcdef"
  COON_MASTER_KEY: "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=",
  COON_GOOGLE_CLIENT_ID: "test-client-id",
  COON_GOOGLE_CLIENT_SECRET: "test-secret",
};

export default defineConfig({
  plugins: [
    cloudflareTest({
      wrangler: { configPath: "./wrangler.toml" },
      miniflare: {
        bindings: { ...TEST_BINDINGS },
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
});
