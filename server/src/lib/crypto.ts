/**
 * At-rest encryption for env documents (plans/03-encryption.md).
 *
 * Everything that touches WebCrypto lives here; routes must never import
 * `crypto.subtle` directly. The AES-GCM key is imported once at boot from
 * `COON_MASTER_KEY` and kept in module scope (non-extractable). Only env values
 * are encrypted — emails/ids/scopes are metadata.
 */

/** Crypto format version, stored as the blob prefix (`c1.<iv>.<ciphertext+tag>`). */
const BLOB_PREFIX = "c1";

/** AES-256 key length in bytes; `COON_MASTER_KEY` must decode to exactly this. */
const KEY_BYTES = 32;

/** AES-GCM nonce length — 96 bits, the WebCrypto-recommended size. */
const IV_BYTES = 12;

/** Session tokens and OAuth state: 32 random bytes -> 43 base64url chars. */
const TOKEN_BYTES = 32;

const BLOB_FORMAT_MESSAGE = "invalid encrypted document format";

let masterKey: CryptoKey | null = null;

/**
 * Imports the master key from its base64 form (`COON_MASTER_KEY`). Throws on
 * anything other than canonical base64 of exactly 32 bytes; the message never
 * includes the key material. Called once at boot (plans/02-data-model.md).
 */
export async function initCrypto(encodedKey: string): Promise<void> {
  let keyBytes: Uint8Array;
  try {
    keyBytes = decodeBase64(encodedKey);
  } catch {
    throw new Error("invalid master key: not base64");
  }
  if (keyBytes.length !== KEY_BYTES) {
    throw new Error(`invalid master key: expected ${KEY_BYTES} bytes`);
  }
  masterKey = await crypto.subtle.importKey("raw", keyBytes, { name: "AES-GCM" }, false, [
    "encrypt",
    "decrypt",
  ]);
}

/**
 * Encrypts one document's values into `c1.<b64url(iv)>.<b64url(ciphertext+tag)>`.
 * Keys are sorted before serialization so the same values always produce the
 * same plaintext; the random IV still makes every blob unique.
 */
export async function encryptDoc(values: Record<string, string>): Promise<string> {
  const key = currentKey();
  const sorted = Object.entries(values).sort(([left], [right]) => compareKeys(left, right));
  const plaintext = new TextEncoder().encode(JSON.stringify(Object.fromEntries(sorted)));

  const iv = new Uint8Array(IV_BYTES);
  crypto.getRandomValues(iv);

  const ciphertext = await crypto.subtle.encrypt({ name: "AES-GCM", iv }, key, plaintext);

  return `${BLOB_PREFIX}.${encodeBase64url(iv)}.${encodeBase64url(new Uint8Array(ciphertext))}`;
}

/**
 * Decrypts a blob produced by `encryptDoc`. The GCM tag is verified by
 * WebCrypto, so tampered ciphertext or a different key throws. A blob that does
 * not carry the `c1` prefix is a server bug: log the event (never the blob) and
 * throw for the 500 path.
 */
export async function decryptDoc(blob: string): Promise<Record<string, string>> {
  const [prefix, ivPart, ciphertextPart] = blob.split(".");
  if (prefix !== BLOB_PREFIX || ivPart === undefined || ciphertextPart === undefined) {
    console.log(JSON.stringify({ event: "crypto_bad_format" }));
    throw new Error(BLOB_FORMAT_MESSAGE);
  }

  const key = currentKey();
  const plaintext = await crypto.subtle.decrypt(
    { name: "AES-GCM", iv: decodeBase64url(ivPart) },
    key,
    decodeBase64url(ciphertextPart),
  );

  const values: Record<string, string> = JSON.parse(new TextDecoder().decode(plaintext));
  return values;
}

/**
 * Lowercase hex SHA-256 of the presented token — the stored `sessions.token_hash`
 * (plans/03-encryption.md). Lookups compare hashes by primary key, never by
 * secret comparison, so no constant-time compare is needed.
 */
export async function hashToken(token: string): Promise<string> {
  const digest = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(token));
  return toHex(new Uint8Array(digest));
}

/** 32 random bytes, base64url without padding: 43 chars sent as the bearer token. */
export function genToken(): string {
  const bytes = new Uint8Array(TOKEN_BYTES);
  crypto.getRandomValues(bytes);
  return encodeBase64url(bytes);
}

/** RFC 7636 S256 challenge: base64url(SHA-256(verifier)), no padding. */
export async function s256Challenge(verifier: string): Promise<string> {
  const digest = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(verifier));
  return encodeBase64url(new Uint8Array(digest));
}

/** ASCII key order — locale-independent, so serialized output stays deterministic. */
function compareKeys(left: string, right: string): number {
  if (left < right) {
    return -1;
  }
  return left > right ? 1 : 0;
}

/** The boot-imported key, or a hard failure when crypto was never initialized. */
function currentKey(): CryptoKey {
  if (masterKey === null) {
    throw new Error("crypto not initialized");
  }
  return masterKey;
}

function encodeBase64url(bytes: Uint8Array): string {
  let binary = "";
  for (const byte of bytes) {
    binary += String.fromCharCode(byte);
  }
  return btoa(binary).replaceAll("+", "-").replaceAll("/", "_").replace(/=+$/, "");
}

function decodeBase64url(value: string): Uint8Array {
  const base64 = value.replaceAll("-", "+").replaceAll("_", "/");
  const padding = base64.length % 4 === 0 ? "" : "=".repeat(4 - (base64.length % 4));
  return decodeBase64(base64 + padding);
}

/** Canonical base64 decode; `atob` throws on non-base64 input. */
function decodeBase64(value: string): Uint8Array {
  const binary = atob(value);
  const bytes = new Uint8Array(binary.length);
  for (let index = 0; index < binary.length; index += 1) {
    bytes[index] = binary.charCodeAt(index);
  }
  return bytes;
}

function toHex(bytes: Uint8Array): string {
  return bytes.reduce((hex, byte) => hex + byte.toString(16).padStart(2, "0"), "");
}
