import { describe, expect, it } from "vitest";
import { getEnv, type TEnvSource } from "../src/env";

const MASTER_KEY = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=";
const OTHER_LENGTH_KEY = "AAAAAAAAAAAAAAAAAAAAAA=="; // base64 of 16 bytes
const NOT_BASE64_KEY = "not-base64!!";

const VALID_ENV: TEnvSource = {
  COON_SERVER_NAME: "coon-dev",
  COON_OWNER_EMAIL: "owner@test.dev",
  COON_MASTER_KEY: MASTER_KEY,
  COON_GOOGLE_CLIENT_ID: "test-client-id",
  COON_GOOGLE_CLIENT_SECRET: "test-secret",
};

function envWith(overrides: Partial<TEnvSource>): TEnvSource {
  return { ...VALID_ENV, ...overrides };
}

describe("getEnv", () => {
  it("accepts a valid environment", () => {
    const env = getEnv({ env: VALID_ENV });
    expect(env.COON_SERVER_NAME).toBe("coon-dev");
    expect(env.COON_OWNER_EMAIL).toBe("owner@test.dev");
    expect(env.COON_GOOGLE_CLIENT_ID).toBe("test-client-id");
  });

  it("defaults COON_SERVER_NAME to coon", () => {
    const env = getEnv({ env: envWith({ COON_SERVER_NAME: undefined }) });
    expect(env.COON_SERVER_NAME).toBe("coon");
  });

  it("rejects a master key that is not base64", () => {
    expect(() => getEnv({ env: envWith({ COON_MASTER_KEY: NOT_BASE64_KEY }) })).toThrow(
      /COON_MASTER_KEY/,
    );
  });

  it("rejects a master key that is not exactly 32 bytes", () => {
    expect(() => getEnv({ env: envWith({ COON_MASTER_KEY: OTHER_LENGTH_KEY }) })).toThrow(
      /COON_MASTER_KEY/,
    );
  });

  it("rejects a missing master key", () => {
    expect(() => getEnv({ env: envWith({ COON_MASTER_KEY: undefined }) })).toThrow(
      /COON_MASTER_KEY/,
    );
  });

  it("rejects an owner email that is not an email", () => {
    expect(() => getEnv({ env: envWith({ COON_OWNER_EMAIL: "owner-at-test.dev" }) })).toThrow(
      /COON_OWNER_EMAIL/,
    );
  });

  it("rejects empty OAuth credentials", () => {
    expect(() => getEnv({ env: envWith({ COON_GOOGLE_CLIENT_ID: "" }) })).toThrow(
      /COON_GOOGLE_CLIENT_ID/,
    );
    expect(() => getEnv({ env: envWith({ COON_GOOGLE_CLIENT_SECRET: "" }) })).toThrow(
      /COON_GOOGLE_CLIENT_SECRET/,
    );
  });

  it("never echoes secret values in the failure message", () => {
    let message = "";
    try {
      getEnv({ env: envWith({ COON_MASTER_KEY: NOT_BASE64_KEY }) });
    } catch (error) {
      message = error instanceof Error ? error.message : String(error);
    }
    expect(message).toContain("COON_MASTER_KEY");
    expect(message).not.toContain(NOT_BASE64_KEY);
  });
});
