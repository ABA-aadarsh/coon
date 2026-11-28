import type { MiddlewareHandler } from "hono";
import { ERROR_STATUS, errorResponse } from "../lib/errors";
import type { TRole, TUser } from "../types";
import type { HonoAppEnv } from "./auth";

/**
 * Role gate shared by the two helpers below (plans/04-auth.md). A missing user
 * means the route was mounted before `authMiddleware` — a wiring bug, answered
 * with 401 instead of trusting an unauthenticated request.
 */
function requireRole(roles: readonly TRole[], message: string): MiddlewareHandler<HonoAppEnv> {
  return async (c, next) => {
    const user: TUser | undefined = c.get("user");
    if (user === undefined) {
      return c.json(errorResponse("UNAUTHORIZED", "missing session"), ERROR_STATUS.UNAUTHORIZED);
    }
    if (!roles.includes(user.role)) {
      return c.json(errorResponse("FORBIDDEN", message), ERROR_STATUS.FORBIDDEN);
    }
    await next();
  };
}

/** Owner or admin — env/project/admin work except admin creation and the owner UI. */
export function requireAdmin(): MiddlewareHandler<HonoAppEnv> {
  return requireRole(["owner", "admin"], "admin or owner required");
}

/** Owner only — admin management and the owner web UI. */
export function requireOwner(): MiddlewareHandler<HonoAppEnv> {
  return requireRole(["owner"], "owner only");
}
