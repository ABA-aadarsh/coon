import { eq, lt } from "drizzle-orm";
import type { TDb } from "../db/client";
import { rateLimits } from "../db/schema";

/** Outcome of one rate-limit check; `retryAfterSeconds` is set only when blocked. */
export type TRateDecision = {
  readonly allowed: boolean;
  readonly retryAfterSeconds: number | null;
};

/**
 * Fixed-window counter in `rate_limits` (plans/04-auth.md). Deterministic:
 * `now` is a parameter, never read from the clock here, so tests can drive the
 * window. Counts the first request of a window, resets a rolled-over window,
 * blocks once the count reaches `max`.
 */
export async function checkRate(
  db: TDb,
  bucket: string,
  now: number,
  windowMs: number,
  max: number,
): Promise<TRateDecision> {
  const [row] = await db
    .select({ count: rateLimits.count, windowStart: rateLimits.windowStart })
    .from(rateLimits)
    .where(eq(rateLimits.bucket, bucket))
    .limit(1);

  if (row === undefined) {
    await db.insert(rateLimits).values({ bucket, count: 1, windowStart: now });
    return { allowed: true, retryAfterSeconds: null };
  }

  if (now - row.windowStart >= windowMs) {
    await db
      .update(rateLimits)
      .set({ count: 1, windowStart: now })
      .where(eq(rateLimits.bucket, bucket));
    return { allowed: true, retryAfterSeconds: null };
  }

  if (row.count >= max) {
    const remainingMs = row.windowStart + windowMs - now;
    return { allowed: false, retryAfterSeconds: Math.ceil(remainingMs / 1000) };
  }

  await db
    .update(rateLimits)
    .set({ count: row.count + 1 })
    .where(eq(rateLimits.bucket, bucket));
  return { allowed: true, retryAfterSeconds: null };
}

/** Daily-cron sweep: drops windows that ended before `now - windowMs`. */
export async function cleanupStale(db: TDb, now: number, windowMs: number): Promise<void> {
  await db.delete(rateLimits).where(lt(rateLimits.windowStart, now - windowMs));
}
