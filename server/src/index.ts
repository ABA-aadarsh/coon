import { count, lt, sql } from "drizzle-orm";
import { Hono } from "hono";
import { adminUiRouter } from "./admin-ui/routes";
import { getClient, type TDb } from "./db/client";
import { oauthChallenges, rateLimits, sessions } from "./db/schema";
import type { TWorkerEnv } from "./env";
import { bootstrap } from "./lib/boot";
import { ERROR_STATUS, errorResponse, jsonErrorHandler, notFoundHandler } from "./lib/errors";
import { cleanupStale } from "./lib/rate";
import { cleanupExpired } from "./lib/sessions";
import { adminAdminsRoutes } from "./routes/admin/admins";
import { adminAuditRoutes } from "./routes/admin/audit";
import { adminProjectsRoutes } from "./routes/admin/projects";
import { adminScopesRoutes } from "./routes/admin/scopes";
import { adminSlotsRoutes } from "./routes/admin/slots";
import { envsRouter } from "./routes/envs";
import { meRouter } from "./routes/me";
import { oauthRouter } from "./routes/oauth";
import { publicRoutes } from "./routes/public";

const app = new Hono<{ Bindings: TWorkerEnv }>();

/**
 * First-request boot guard. `bootstrap` validates the env and ensures the
 * `server_meta` + owner rows (idempotent: one SELECT + one batch), so it runs
 * once per isolate and every later request skips it. If the env is invalid the
 * worker refuses to serve — a misconfigured deployment fails loudly instead of
 * half-starting (plans/02-data-model.md, plans/03-encryption.md).
 */
let booted = false;

app.use("*", async (c, next) => {
  if (!booted) {
    try {
      await bootstrap(c.env.DB, c.env);
      booted = true;
    } catch (error) {
      const name = error instanceof Error ? error.name : "UnknownError";
      const message = error instanceof Error ? error.message : String(error);
      console.error(JSON.stringify({ event: "boot_failed", name, message }));
      return c.json(
        errorResponse("SERVER_ERROR", "server failed to start"),
        ERROR_STATUS.SERVER_ERROR,
      );
    }
  }
  await next();
});

// Every router carries absolute paths and its own per-route guards, so they all
// mount at "/" — a guarded sub-app with a wildcard middleware would leak into
// its siblings (plans/05-server-api.md).
app.route("/", publicRoutes);
app.route("/", oauthRouter);
app.route("/", meRouter);
app.route("/", envsRouter());
app.route("/", adminSlotsRoutes);
app.route("/", adminAdminsRoutes);
app.route("/", adminProjectsRoutes);
app.route("/", adminScopesRoutes);
app.route("/", adminAuditRoutes);

// Owner web UI pages and form actions (plans/11-admin-ui.md). Mounted after the
// JSON API routers and before the catch-all, so the UI's page routes resolve
// while unknown paths still get the JSON 404 envelope.
app.route("/", adminUiRouter());

// Registered last so it never shadows a real route; catches unknown paths and
// trailing-slash variants (`/api/v1/config/`) with the JSON 404 envelope.
app.all("*", notFoundHandler);

app.onError(jsonErrorHandler);

/** Audit-log retention: 90 days (plans/06-audit.md). */
const AUDIT_RETENTION_MS = 90 * 86_400_000;

/** Rate-limit buckets keep the same retention as audit rows (plans/04-auth.md). */
const RATE_RETENTION_MS = 90 * 86_400_000;

/** Rows per retention statement; plans/06-audit.md fixes the batch at 500. */
const AUDIT_DELETE_BATCH = 500;

/**
 * Wall-clock budget for one cron run. Cron invocations have a short platform
 * limit; a larger backlog stops here and is picked up by the next run.
 */
const CRON_BUDGET_MS = 9_000;

/**
 * Deletes audit rows older than the retention window in bounded batches,
 * returning how many rows this run removed. Each call deletes at most
 * `AUDIT_DELETE_BATCH` rows, so a 1200-row backlog takes three passes.
 */
async function pruneAuditLog(db: TDb, now: number): Promise<number> {
  const cutoff = now - AUDIT_RETENTION_MS;
  const deadline = now + CRON_BUDGET_MS;
  let deletedTotal = 0;

  for (;;) {
    const result = await db.run(sql`
      DELETE FROM audit_log
      WHERE id IN (
        SELECT id FROM audit_log WHERE at < ${cutoff} ORDER BY at LIMIT ${AUDIT_DELETE_BATCH}
      )
    `);
    const deleted = result.meta.changes;
    deletedTotal += deleted;

    // A short batch means the backlog is drained; the deadline keeps a huge
    // backlog from overrunning the cron invocation.
    if (deleted < AUDIT_DELETE_BATCH || Date.now() >= deadline) {
      return deletedTotal;
    }
  }
}

/**
 * The parts of the Workers cron contract the cleanup reads. Narrower than
 * `ScheduledController`/`ExecutionContext` on purpose: the handler ignores both,
 * and the narrower shape lets tests invoke it directly (standing in for
 * `wrangler --test-scheduled`, plans/12-server-testing.md).
 */
export type TScheduledEvent = { readonly cron: string; readonly scheduledTime: number };

export type TScheduledContext = { readonly waitUntil: (promise: Promise<unknown>) => void };

/**
 * Daily cron (plans/06-audit.md, plans/04-auth.md): audit retention, expired
 * sessions, expired OAuth challenges and stale rate-limit buckets. Logs counts
 * only — never values, tokens, states or emails.
 */
export async function scheduled(
  _event: TScheduledEvent,
  env: TWorkerEnv,
  _ctx: TScheduledContext,
): Promise<void> {
  const db = getClient(env.DB);
  const now = Date.now();

  const auditDeleted = await pruneAuditLog(db, now);

  const expiredSessions = await db
    .select({ n: count() })
    .from(sessions)
    .where(lt(sessions.expiresAt, now));
  await cleanupExpired(db);

  const expiredChallenges = await db
    .select({ n: count() })
    .from(oauthChallenges)
    .where(lt(oauthChallenges.expiresAt, now));
  await db.delete(oauthChallenges).where(lt(oauthChallenges.expiresAt, now));

  const staleRateWindows = await db
    .select({ n: count() })
    .from(rateLimits)
    .where(lt(rateLimits.windowStart, now - RATE_RETENTION_MS));
  await cleanupStale(db, now, RATE_RETENTION_MS);

  console.log(
    JSON.stringify({
      event: "cron_cleanup",
      auditDeleted,
      sessionsDeleted: expiredSessions[0]?.n ?? 0,
      challengesDeleted: expiredChallenges[0]?.n ?? 0,
      rateBucketsDeleted: staleRateWindows[0]?.n ?? 0,
    }),
  );
}

// The default export carries both the HTTP handler and the cron handler; wrangler
// dispatches on the property names (plans/00-architecture.md). Keep the app as
// the object itself so tests can still call `app.request(...)`.
const worker = Object.assign(app, { scheduled });

export default worker;
