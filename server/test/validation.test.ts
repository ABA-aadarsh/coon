import { describe, expect, it } from "vitest";
import { ZEmail, ZEnvKey, ZEnvMap, ZEnvValue, ZId } from "../src/types";

/** Domain schema rules from plans/02-data-model.md (unit matrix in 12-server-testing.md). */
function envMapWithKeys(count: number): Record<string, string> {
  const values: Record<string, string> = {};
  for (let index = 0; index < count; index += 1) {
    values[`KEY_${index}`] = "value";
  }
  return values;
}

describe("ZEnvKey", () => {
  it("accepts letters, digits, underscores and a leading underscore", () => {
    for (const key of ["A", "abc", "ABC_123", "_", "_PRIVATE"]) {
      expect(ZEnvKey.safeParse(key).success).toBe(true);
    }
  });

  it("rejects keys that are not shell-identifier shaped", () => {
    for (const key of ["1A", "a-b", "", "A B", "a.b", "KEY="]) {
      expect(ZEnvKey.safeParse(key).success).toBe(false);
    }
  });
});

describe("ZEnvValue", () => {
  it("accepts a value of exactly 64_000 chars", () => {
    expect(ZEnvValue.safeParse("x".repeat(64_000)).success).toBe(true);
  });

  it("rejects a value of 64_001 chars", () => {
    expect(ZEnvValue.safeParse("x".repeat(64_001)).success).toBe(false);
  });
});

describe("ZEnvMap", () => {
  it("accepts an empty document", () => {
    expect(ZEnvMap.safeParse({})).toEqual({ success: true, data: {} });
  });

  it("accepts exactly 500 keys", () => {
    expect(ZEnvMap.safeParse(envMapWithKeys(500)).success).toBe(true);
  });

  it("rejects 501 keys", () => {
    const result = ZEnvMap.safeParse(envMapWithKeys(501));
    expect(result.success).toBe(false);
    if (!result.success) {
      expect(result.error.issues[0]?.message).toContain("500");
    }
  });

  it("rejects an invalid key inside the map", () => {
    expect(ZEnvMap.safeParse({ "1BAD": "value" }).success).toBe(false);
  });
});

describe("ZEmail", () => {
  it("lowercases the address", () => {
    expect(ZEmail.parse("Owner.Test@Example.DEV")).toBe("owner.test@example.dev");
  });

  it("rejects values that are not emails", () => {
    for (const value of ["owner-at-test.dev", "owner@test", "", "owner@test."]) {
      expect(ZEmail.safeParse(value).success).toBe(false);
    }
  });
});

describe("ZId", () => {
  it("accepts a UUID v4", () => {
    expect(ZId.safeParse(crypto.randomUUID()).success).toBe(true);
  });

  it("rejects a non-uuid string", () => {
    expect(ZId.safeParse("not-a-uuid").success).toBe(false);
  });
});
