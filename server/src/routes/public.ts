import { eq } from "drizzle-orm";
import { Hono } from "hono";
import { z } from "zod";
import { getClient } from "../db/client";
import { serverMeta } from "../db/schema";
import { getEnv, type TWorkerEnv } from "../env";
import { ZConfigResponse } from "../types";

const ZHealthResponse = z.object({ ok: z.literal(true) });

/** Unauthenticated routes: liveness and pre-login config. */
export const publicRoutes = new Hono<{ Bindings: TWorkerEnv }>();

publicRoutes.get("/health", (c) => c.json(ZHealthResponse.parse({ ok: true })));

publicRoutes.get("/api/v1/config", async (c) => {
  const env = getEnv(c);

  // The name is fixed at first boot in `server_meta` (plans/02-data-model.md
  // Bootstrap #2, plans/16-release.md): a later COON_SERVER_NAME change must not
  // rename a live server. The env var only covers a row-less database.
  const [meta] = await getClient(c.env.DB)
    .select({ serverName: serverMeta.serverName })
    .from(serverMeta)
    .where(eq(serverMeta.id, 1))
    .limit(1);

  const config = ZConfigResponse.parse({
    serverName: meta?.serverName ?? env.COON_SERVER_NAME,
    apiVersion: "v1",
    // Never the secret: only the client id is public (plans/05-server-api.md).
    githubClientId: env.COON_GITHUB_CLIENT_ID,
  });
  return c.json(config);
});
