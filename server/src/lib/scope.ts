import { and, eq } from "drizzle-orm";
import type { TDb } from "../db/client";
import { scopeApps, scopes } from "../db/schema";
import type { TUser } from "../types";

/** The two independent permission bits a scope carries. */
type TPermission = "read" | "write";

/**
 * Single source of truth for env access (plans/04-auth.md permission matrix).
 *
 * Owner and admin bypass scopes entirely — [REVIEW-DECISION: admins bypass scope
 * checks, see 17-open-questions #1]. A regular user needs a scope row for the
 * project, the matching bit set, and either no per-app rows (whole project,
 * including apps created later) or the app id in the per-app set.
 */
async function canAccess(
  db: TDb,
  user: TUser,
  projectId: string,
  appId: string,
  permission: TPermission,
): Promise<boolean> {
  if (user.role === "owner" || user.role === "admin") {
    return true;
  }

  const [scope] = await db
    .select({ id: scopes.id, canRead: scopes.canRead, canWrite: scopes.canWrite })
    .from(scopes)
    .where(and(eq(scopes.userId, user.id), eq(scopes.projectId, projectId)))
    .limit(1);

  if (scope === undefined) {
    return false;
  }

  const granted = permission === "read" ? scope.canRead : scope.canWrite;
  if (!granted) {
    return false;
  }

  const appRows = await db
    .select({ appId: scopeApps.appId })
    .from(scopeApps)
    .where(eq(scopeApps.scopeId, scope.id));

  if (appRows.length === 0) {
    return true;
  }

  return appRows.some((row) => row.appId === appId);
}

/** May `user` read env values of (`projectId`, `appId`)? */
export async function canRead(
  db: TDb,
  user: TUser,
  projectId: string,
  appId: string,
): Promise<boolean> {
  return canAccess(db, user, projectId, appId, "read");
}

/** May `user` write env values of (`projectId`, `appId`)? Independent of read. */
export async function canWrite(
  db: TDb,
  user: TUser,
  projectId: string,
  appId: string,
): Promise<boolean> {
  return canAccess(db, user, projectId, appId, "write");
}
