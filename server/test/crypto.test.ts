import { beforeAll, describe, expect, it, vi } from "vitest";
import {
  decryptDoc,
  encryptDoc,
  genToken,
  hashToken,
  initCrypto,
  s256Challenge,
} from "../src/lib/crypto";

/** base64 of the 32 ASCII bytes "0123456789abcdef0123456789abcdef". */
const MASTER_KEY = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=";
/** base64 of 32 zero bytes — a second valid key, distinct from MASTER_KEY. */
const OTHER_KEY = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=";
/** base64 of only 16 bytes. */
const SHORT_KEY = "AAAAAAAAAAAAAAAAAAAAAA==";
const NOT_BASE64_KEY = "not-base64!!";

/**
 * The master key lives in module state, so the uninitialized cases must run
 * before the first `initCrypto` call. Vitest keeps in-file test order.
 */
describe("crypto before initialization", () => {
  it("rejects encrypting", async () => {
    await expect(encryptDoc({ A: "1" })).rejects.toThrow(/not initialized/);
  });

  it("rejects decrypting", async () => {
    await expect(decryptDoc("c1.a.b")).rejects.toThrow(/not initialized/);
  });

  it("rejects a key that is not exactly 32 bytes", async () => {
    await expect(initCrypto(SHORT_KEY)).rejects.toThrow(/32 bytes/);
  });

  it("rejects a key that is not base64", async () => {
    await expect(initCrypto(NOT_BASE64_KEY)).rejects.toThrow(/not base64/);
  });

  it("never echoes key material in the failure message", async () => {
    let message = "";
    try {
      await initCrypto(NOT_BASE64_KEY);
    } catch (error) {
      message = error instanceof Error ? error.message : String(error);
    }
    expect(message).not.toContain(NOT_BASE64_KEY);
  });
});

describe("crypto after initialization", () => {
  beforeAll(async () => {
    await initCrypto(MASTER_KEY);
  });

  it("roundtrips a document", async () => {
    const values = { DATABASE_URL: "postgres://local", API_KEY: "secret", DEBUG: "1" };
    const blob = await encryptDoc(values);
    await expect(decryptDoc(blob)).resolves.toEqual(values);
  });

  it("produces the c1.<iv>.<ciphertext+tag> blob format", async () => {
    const blob = await encryptDoc({ A: "1" });
    expect(blob).toMatch(/^c1\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+$/);
  });

  it("serializes keys in sorted order for deterministic plaintext", async () => {
    // Input order is b, a; the decrypted object must come back a, b.
    const decrypted = await decryptDoc(await encryptDoc({ b: "2", a: "1" }));
    expect(Object.keys(decrypted)).toEqual(["a", "b"]);
    expect(decrypted).toEqual({ a: "1", b: "2" });
  });

  it("uses a fresh random IV per encryption", async () => {
    const first = await encryptDoc({ A: "1" });
    const second = await encryptDoc({ A: "1" });
    expect(first).not.toBe(second);
  });

  it("rejects tampered ciphertext", async () => {
    const blob = await encryptDoc({ A: "1" });
    const [prefix, iv, ciphertext] = blob.split(".");
    const flipped = ciphertext?.startsWith("A")
      ? `B${ciphertext?.slice(1)}`
      : `A${ciphertext?.slice(1)}`;
    await expect(decryptDoc(`${prefix}.${iv}.${flipped}`)).rejects.toThrow();
  });

  it("logs and rejects a blob without the c1 prefix, never echoing the blob", async () => {
    const log = vi.spyOn(console, "log").mockImplementation(() => {});
    const blob = "v2.badcipher.padding";

    await expect(decryptDoc(blob)).rejects.toThrow(/invalid encrypted document format/);

    expect(log).toHaveBeenCalledTimes(1);
    const logged = log.mock.calls.map((call) => call.join(" ")).join("\n");
    expect(logged).toContain("crypto_bad_format");
    expect(logged).not.toContain(blob);
    log.mockRestore();
  });

  it("hashes tokens to stable 64-char lowercase hex", async () => {
    const first = await hashToken("session-token");
    const second = await hashToken("session-token");

    expect(first).toBe(second);
    expect(first).toMatch(/^[0-9a-f]{64}$/);
    await expect(hashToken("other-token")).resolves.not.toBe(first);
  });

  it("generates 43-char unpadded base64url tokens", () => {
    const token = genToken();
    expect(token).toHaveLength(43);
    expect(token).toMatch(/^[A-Za-z0-9_-]+$/);
    expect(genToken()).not.toBe(token);
  });

  it("computes the RFC 7636 S256 challenge", async () => {
    const challenge = await s256Challenge("dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk");
    // RFC 7636 Appendix B (the brief quoted a corrupted last 6 chars).
    expect(challenge).toBe("E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM");
  });

  it("fails to decrypt under a different key", async () => {
    const blob = await encryptDoc({ A: "1" });
    await initCrypto(OTHER_KEY);
    await expect(decryptDoc(blob)).rejects.toThrow();
  });
});
