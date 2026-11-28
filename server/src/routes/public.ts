import { Hono } from "hono";
import { z } from "zod";
import { getEnv, type TWorkerEnv } from "../env";
import { ZConfigResponse } from "../types";

const ZHealthResponse = z.object({ ok: z.literal(true) });

/** Unauthenticated routes: liveness and pre-login config. */
export const publicRoutes = new Hono<{ Bindings: TWorkerEnv }>();

publicRoutes.get("/health", (c) => c.json(ZHealthResponse.parse({ ok: true })));

publicRoutes.get("/api/v1/config", (c) => {
  const env = getEnv(c);
  const config = ZConfigResponse.parse({
    serverName: env.COON_SERVER_NAME,
    apiVersion: "v1",
    // Never the secret: only the client id is public (plans/05-server-api.md).
    googleClientId: env.COON_GOOGLE_CLIENT_ID,
  });
  return c.json(config);
});
