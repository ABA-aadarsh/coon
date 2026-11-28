import { Hono } from "hono";
import { getEnv, type TWorkerEnv } from "./env";
import { jsonErrorHandler, notFoundHandler } from "./lib/errors";
import { publicRoutes } from "./routes/public";

const app = new Hono<{ Bindings: TWorkerEnv }>();

// Fail fast: an invalid master key / owner email / OAuth pair is a misconfigured
// worker, not a per-route surprise (plans/03-encryption.md).
app.use("*", async (c, next) => {
  getEnv(c);
  await next();
});

app.route("/", publicRoutes);

// Registered last so it never shadows a real route; catches unknown paths and
// trailing-slash variants (`/api/v1/config/`) with the JSON 404 envelope.
app.all("*", notFoundHandler);

app.onError(jsonErrorHandler);

export default app;
