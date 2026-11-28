import { Hono } from "hono";
import type { TWorkerEnv } from "./env";
import { bootstrap } from "./lib/boot";
import { ERROR_STATUS, errorResponse, jsonErrorHandler, notFoundHandler } from "./lib/errors";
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

app.route("/", publicRoutes);

// Registered last so it never shadows a real route; catches unknown paths and
// trailing-slash variants (`/api/v1/config/`) with the JSON 404 envelope.
app.all("*", notFoundHandler);

app.onError(jsonErrorHandler);

export default app;
