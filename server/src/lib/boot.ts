import { eq } from "drizzle-orm";
import { getClient } from "../db/client";
import { serverMeta, users } from "../db/schema";
import { getEnv, type TEnvSource } from "../env";
import { initCrypto } from "./crypto";

/** Schema version written on first boot; bumped by the PR that adds a migration. */
const SCHEMA_VERSION = 1;

/** What a boot run reports — only what the boot log needs. */
export type TBootResult = { readonly ownerCreated: boolean };

/**
 * Idempotent bootstrap, safe to call on every boot (plans/02-data-model.md):
 *
 * 1. validate env first — a bad secret must fail before any row is written;
 * 2. ensure the single `server_meta` row (insert-if-absent; a later
 *    `COON_SERVER_NAME` change is ignored, the name is fixed at first boot);
 * 3. ensure the owner row — created from `COON_OWNER_EMAIL` only when no
 *    `role = "owner"` row exists, never overwritten (owner is immutable).
 *
 * The `server_meta` insert no-ops on conflict, so only one SELECT is needed to
 * decide the batch shape, and both writes still land in a single D1 batch.
 */
export async function bootstrap(db: D1Database, source: TEnvSource): Promise<TBootResult> {
  const env = getEnv({ env: source });

  // Import the AES-GCM master key before any write: a bad secret aborts boot
  // exactly like an invalid env value (plans/03-encryption.md).
  await initCrypto(env.COON_MASTER_KEY);

  const client = getClient(db);
  const [existingOwner] = await client
    .select({ id: users.id })
    .from(users)
    .where(eq(users.role, "owner"))
    .limit(1);

  const now = Date.now();

  const metaInsert = client
    .insert(serverMeta)
    .values({
      id: 1,
      serverName: env.COON_SERVER_NAME,
      schemaVersion: SCHEMA_VERSION,
      createdAt: now,
    })
    .onConflictDoNothing();

  const ownerInsert = existingOwner
    ? null
    : client.insert(users).values({
        id: crypto.randomUUID(),
        email: env.COON_OWNER_EMAIL,
        githubLogin: null,
        githubId: null,
        name: null,
        role: "owner",
        createdAt: now,
        updatedAt: now,
      });

  await client.batch(ownerInsert ? [metaInsert, ownerInsert] : [metaInsert]);

  const ownerCreated = existingOwner === undefined;
  // Emails are never logged (plans/01-standards.md logging rules).
  console.log(JSON.stringify({ event: "boot", ownerCreated }));
  return { ownerCreated };
}
