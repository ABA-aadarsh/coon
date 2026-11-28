import { applyD1Migrations, env } from "cloudflare:test";
import { beforeAll, describe, expect, it } from "vitest";
import { getClient } from "../src/db/client";
import { checkRate, cleanupStale } from "../src/lib/rate";

/** OAuth login policy from plans/04-auth.md: 10 minutes, 10 requests per ip bucket. */
const WINDOW_MS = 600_000;
const MAX = 3;
const NOW = 1_730_000_000_000;

beforeAll(async () => {
  await applyD1Migrations(env.DB, env.TEST_MIGRATIONS);
});

const db = getClient(env.DB);

function bucketFor(name: string): string {
  return `oauth:${name}`;
}

async function bucketRow(bucket: string): Promise<{ count: number; window_start: number } | null> {
  return env.DB.prepare("SELECT count, window_start FROM rate_limits WHERE bucket = ?")
    .bind(bucket)
    .first<{ count: number; window_start: number }>();
}

describe("checkRate", () => {
  it("allows the first hit and starts the window", async () => {
    const bucket = bucketFor("first");
    const decision = await checkRate(db, bucket, NOW, WINDOW_MS, MAX);

    expect(decision).toEqual({ allowed: true, retryAfterSeconds: null });
    expect(await bucketRow(bucket)).toEqual({ count: 1, window_start: NOW });
  });

  it("counts hits up to the max, then blocks with retryAfterSeconds", async () => {
    const bucket = bucketFor("limit");
    for (let hit = 1; hit <= MAX; hit += 1) {
      await expect(checkRate(db, bucket, NOW, WINDOW_MS, MAX)).resolves.toEqual({
        allowed: true,
        retryAfterSeconds: null,
      });
    }

    // 4th request, 90s into the window: 510s of the 600s window remain.
    const blocked = await checkRate(db, bucket, NOW + 90_000, WINDOW_MS, MAX);
    expect(blocked).toEqual({ allowed: false, retryAfterSeconds: 510 });
    expect((await bucketRow(bucket))?.count).toBe(MAX);
  });

  it("resets the counter when the window has rolled over", async () => {
    const bucket = bucketFor("rollover");
    await checkRate(db, bucket, NOW, WINDOW_MS, MAX);
    await checkRate(db, bucket, NOW, WINDOW_MS, MAX);

    const afterWindow = NOW + WINDOW_MS;
    const decision = await checkRate(db, bucket, afterWindow, WINDOW_MS, MAX);

    expect(decision).toEqual({ allowed: true, retryAfterSeconds: null });
    expect(await bucketRow(bucket)).toEqual({ count: 1, window_start: afterWindow });
  });
});

describe("cleanupStale", () => {
  it("deletes buckets whose window ended, and only those", async () => {
    const stale = bucketFor("stale");
    const fresh = bucketFor("fresh");
    const staleStart = NOW - 2 * WINDOW_MS;
    await checkRate(db, stale, staleStart, WINDOW_MS, MAX);
    await checkRate(db, fresh, NOW, WINDOW_MS, MAX);

    await cleanupStale(db, NOW, WINDOW_MS);

    expect(await bucketRow(stale)).toBeNull();
    expect(await bucketRow(fresh)).not.toBeNull();
  });
});
