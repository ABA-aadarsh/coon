import { type DrizzleD1Database, drizzle } from "drizzle-orm/d1";
import * as schema from "./schema";

/** Drizzle client bound to the D1 database, schema-aware (`db.query.*` typed). */
export type TDb = DrizzleD1Database<typeof schema>;

/**
 * Creates a Drizzle client for a D1 binding. Drizzle types rows from the schema,
 * so no `as` narrowing helper is needed anywhere in this module — the one
 * allowed cast per module (plans/01-standards.md) stays unused on purpose.
 */
export function createClient(d1: D1Database): TDb {
  return drizzle(d1, { schema });
}

let cached: { readonly d1: D1Database; readonly client: TDb } | undefined;

/**
 * Cached-per-binding accessor: Workers reuse the same `D1Database` object for
 * the isolate's lifetime, so the Drizzle wrapper is built once per binding.
 * A different binding (test isolation, local vs remote) rebuilds it.
 */
export function getClient(d1: D1Database): TDb {
  if (cached?.d1 !== d1) {
    cached = { d1, client: createClient(d1) };
  }
  return cached.client;
}
