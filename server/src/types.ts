import { z } from "zod";

/** Public server config, served by `GET /api/v1/config` (see plans/05-server-api.md). */
export const ZConfigResponse = z.object({
  serverName: z.string(),
  apiVersion: z.literal("v1"),
  googleClientId: z.string(),
});

export type TConfigResponse = z.infer<typeof ZConfigResponse>;
