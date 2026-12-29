import { z } from "zod";
import { ZId } from "../types";

/**
 * Ephemeral chat wire contract shared by the Worker routes, the Durable Object
 * and tests (plans/sprint-2/04-implementation-contract.md). Only schemas and
 * small pure helpers live here: no storage, no logging, no Node-only imports.
 */

export const CHAT_PROTOCOL_VERSION = 1;

/** Hard limit on one UTF-8 text frame, checked before `JSON.parse`. */
export const CHAT_MAX_FRAME_BYTES = 131_072;

/** Declared and decrypted plaintext cap per message. */
export const CHAT_MAX_PLAINTEXT_BYTES = 8_192;

/** Room cap including the creator. */
export const CHAT_MAX_MEMBERS = 8;

/** Recipients per message (every other member at most). */
export const CHAT_MAX_RECIPIENTS = 7;

/** HPKE `enc` (32) + GCM tag (16) overhead over the plaintext cap. */
export const CHAT_MIN_CIPHERTEXT_BYTES = 48;

export const CHAT_MAX_CIPHERTEXT_BYTES = CHAT_MAX_PLAINTEXT_BYTES + CHAT_MIN_CIPHERTEXT_BYTES;

export const CHAT_DEFAULT_TTL_SECONDS = 600;

export const CHAT_MIN_TTL_SECONDS = 60;

export const CHAT_MAX_TTL_SECONDS = 3_600;

/** Member cache lifetime in the Durable Object (D1 remains authoritative). */
export const CHAT_MEMBER_CACHE_MS = 5_000;

/** Rejected frames tolerated on one socket before close 4008. */
export const CHAT_BAD_FRAME_LIMIT = 3;

export const CHAT_RATE_BURST = 10;

export const CHAT_RATE_WINDOW_MS = 10_000;

export const CHAT_RATE_SUSTAINED = 20;

/** Sendable close codes from the contract. */
export const CHAT_CLOSE_ROOM = 4001;

export const CHAT_CLOSE_REPLACED = 4002;

export const CHAT_CLOSE_VERSION = 4003;

export const CHAT_CLOSE_REMOVED = 4004;

export const CHAT_CLOSE_BAD_FRAME = 4008;

const BASE64URL_PATTERN = /^[A-Za-z0-9_-]+$/;

/** Strict unpadded base64url decode: alphabet, canonical length and trailing bits. */
export function decodeBase64Url(value: string): Uint8Array | null {
  if (value === "" || !BASE64URL_PATTERN.test(value) || value.length % 4 === 1) {
    return null;
  }
  const padded =
    value.replace(/-/g, "+").replace(/_/g, "/") + "=".repeat((4 - (value.length % 4)) % 4);
  try {
    const binary = atob(padded);
    const bytes = new Uint8Array(binary.length);
    for (let index = 0; index < binary.length; index += 1) {
      bytes[index] = binary.charCodeAt(index);
    }
    return encodeBase64Url(bytes) === value ? bytes : null;
  } catch {
    return null;
  }
}

/** Unpadded base64url encode (the only encoder the chat paths use). */
export function encodeBase64Url(bytes: Uint8Array): string {
  let binary = "";
  for (const byte of bytes) {
    binary += String.fromCharCode(byte);
  }
  return btoa(binary).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
}

function ZBase64UrlBytes(length: number) {
  return z.string().refine((value) => decodeBase64Url(value)?.length === length, {
    message: `must be base64url of ${length} bytes`,
  });
}

function ZCiphertext() {
  return z.string().refine(
    (value) => {
      const bytes = decodeBase64Url(value);
      return (
        bytes !== null &&
        bytes.length >= CHAT_MIN_CIPHERTEXT_BYTES &&
        bytes.length <= CHAT_MAX_CIPHERTEXT_BYTES
      );
    },
    { message: "must be base64url ciphertext of 48 to 8240 bytes" },
  );
}

const ZSafeNonNegativeInt = z
  .number()
  .int()
  .min(0)
  .max(Number.MAX_SAFE_INTEGER)
  .refine((value) => Number.isSafeInteger(value), { message: "must be a safe integer" });

/** Room membership role as exposed over HTTP and in presence frames. */
export const ZChatRoomRole = z.enum(["creator", "member"]);

export type TChatRoomRole = z.infer<typeof ZChatRoomRole>;

/** Public key announcement payload, shared by presence.key and hello members. */
export const ZChatKey = z
  .object({
    sid: ZBase64UrlBytes(16),
    hpkePub: ZBase64UrlBytes(32),
    sigPub: ZBase64UrlBytes(32),
    sig: ZBase64UrlBytes(64),
  })
  .strict();

export type TChatKey = z.infer<typeof ZChatKey>;

export const ZChatRecipient = z
  .object({
    userId: ZId,
    ct: ZCiphertext(),
  })
  .strict();

export type TChatRecipient = z.infer<typeof ZChatRecipient>;

export const ZChatKeyAnnounce = z
  .object({
    v: z.literal(1),
    type: z.literal("key.announce"),
    sid: ZBase64UrlBytes(16),
    hpkePub: ZBase64UrlBytes(32),
    sigPub: ZBase64UrlBytes(32),
    sig: ZBase64UrlBytes(64),
  })
  .strict();

export type TChatKeyAnnounce = z.infer<typeof ZChatKeyAnnounce>;

/**
 * `to` must be 1..7 entries sorted strictly ascending by userId (which also
 * rules out duplicates). The self check depends on the attached socket identity
 * and runs in the Durable Object.
 */
export const ZChatMsg = z
  .object({
    v: z.literal(1),
    type: z.literal("msg"),
    msgId: ZBase64UrlBytes(16),
    sid: ZBase64UrlBytes(16),
    n: ZSafeNonNegativeInt,
    ts: ZSafeNonNegativeInt,
    plaintextBytes: z.number().int().min(0).max(CHAT_MAX_PLAINTEXT_BYTES),
    to: z
      .array(ZChatRecipient)
      .min(1)
      .max(CHAT_MAX_RECIPIENTS)
      .refine(
        (recipients) =>
          recipients.every(
            (recipient, index) =>
              index === 0 || recipient.userId > (recipients[index - 1]?.userId ?? ""),
          ),
        { message: "recipients must be unique and sorted by userId" },
      ),
    sig: ZBase64UrlBytes(64),
  })
  .strict();

export type TChatMsg = z.infer<typeof ZChatMsg>;

/** The only two client frame types; unknown keys and types are rejected. */
export const ZChatClientFrame = z.discriminatedUnion("type", [ZChatKeyAnnounce, ZChatMsg]);

export type TChatClientFrame = z.infer<typeof ZChatClientFrame>;

export const ZChatErrorCode = z.enum([
  "BAD_FRAME",
  "UNSUPPORTED_VERSION",
  "NOT_A_MEMBER",
  "RECIPIENT_UNAVAILABLE",
  "RATE_LIMITED",
  "TOO_LARGE",
  "ROOM_CLOSED",
  "INTERNAL_ERROR",
]);

export type TChatErrorCode = z.infer<typeof ZChatErrorCode>;

/** Fixed short sentences; never frame content (contract section "error"). */
export const CHAT_ERROR_MESSAGES: Readonly<Record<TChatErrorCode, string>> = {
  BAD_FRAME: "bad frame",
  UNSUPPORTED_VERSION: "unsupported protocol version",
  NOT_A_MEMBER: "not a member",
  RECIPIENT_UNAVAILABLE: "recipient unavailable",
  RATE_LIMITED: "rate limited",
  TOO_LARGE: "frame too large",
  ROOM_CLOSED: "room closed",
  INTERNAL_ERROR: "internal error",
};

export const ZChatErrorFrame = z
  .object({
    v: z.literal(1),
    type: z.literal("error"),
    code: ZChatErrorCode,
    message: z.string(),
    ref: z.string().optional(),
  })
  .strict();

export type TChatErrorFrame = z.infer<typeof ZChatErrorFrame>;

/** Builds a fixed error frame; `ref` carries only the msgId when present. */
export function chatErrorFrame(code: TChatErrorCode, ref?: string): TChatErrorFrame {
  const frame: TChatErrorFrame = {
    v: CHAT_PROTOCOL_VERSION,
    type: "error",
    code,
    message: CHAT_ERROR_MESSAGES[code],
  };
  if (ref !== undefined) {
    frame.ref = ref;
  }
  return frame;
}

export const ZChatHelloMember = z
  .object({
    userId: ZId,
    name: z.string(),
    role: ZChatRoomRole,
    connId: z.string(),
    key: ZChatKey.optional(),
  })
  .strict();

export type TChatHelloMember = z.infer<typeof ZChatHelloMember>;

export const ZChatHello = z
  .object({
    v: z.literal(1),
    type: z.literal("hello"),
    roomId: z.string(),
    expiresAt: z.number(),
    you: z
      .object({
        userId: ZId,
        name: z.string(),
        role: ZChatRoomRole,
        connId: z.string(),
      })
      .strict(),
    members: z.array(ZChatHelloMember),
    maxPlaintextBytes: z.number(),
    maxMembers: z.number(),
  })
  .strict();

export type TChatHello = z.infer<typeof ZChatHello>;

export const ZChatPresenceJoin = z
  .object({
    v: z.literal(1),
    type: z.literal("presence.join"),
    member: z
      .object({
        userId: ZId,
        name: z.string(),
        role: ZChatRoomRole,
        connId: z.string(),
      })
      .strict(),
  })
  .strict();

export type TChatPresenceJoin = z.infer<typeof ZChatPresenceJoin>;

export const ZChatPresenceKey = z
  .object({
    v: z.literal(1),
    type: z.literal("presence.key"),
    userId: ZId,
    connId: z.string(),
    key: ZChatKey,
  })
  .strict();

export type TChatPresenceKey = z.infer<typeof ZChatPresenceKey>;

export const ZChatPresenceLeaveReason = z.enum([
  "left",
  "replaced",
  "removed",
  "closed",
  "expired",
]);

export type TChatPresenceLeaveReason = z.infer<typeof ZChatPresenceLeaveReason>;

export const ZChatPresenceLeave = z
  .object({
    v: z.literal(1),
    type: z.literal("presence.leave"),
    userId: ZId,
    connId: z.string(),
    reason: ZChatPresenceLeaveReason,
  })
  .strict();

export type TChatPresenceLeave = z.infer<typeof ZChatPresenceLeave>;

export const ZChatServerMsg = z
  .object({
    v: z.literal(1),
    type: z.literal("msg"),
    from: ZId,
    fromConnId: z.string(),
    msgId: ZBase64UrlBytes(16),
    sid: ZBase64UrlBytes(16),
    n: ZSafeNonNegativeInt,
    ts: ZSafeNonNegativeInt,
    plaintextBytes: z.number().int().min(0).max(CHAT_MAX_PLAINTEXT_BYTES),
    to: z.array(ZChatRecipient).min(1).max(CHAT_MAX_RECIPIENTS),
    sig: ZBase64UrlBytes(64),
    at: z.number(),
  })
  .strict();

export type TChatServerMsg = z.infer<typeof ZChatServerMsg>;

export const ZChatAck = z
  .object({
    v: z.literal(1),
    type: z.literal("ack"),
    msgId: ZBase64UrlBytes(16),
    at: z.number(),
  })
  .strict();

export type TChatAck = z.infer<typeof ZChatAck>;

export const ZChatClosedReason = z.enum(["closed", "expired"]);

export type TChatClosedReason = z.infer<typeof ZChatClosedReason>;

export const ZChatRoomClosed = z
  .object({
    v: z.literal(1),
    type: z.literal("room.closed"),
    reason: ZChatClosedReason,
  })
  .strict();

export type TChatRoomClosed = z.infer<typeof ZChatRoomClosed>;

export const ZChatServerFrame = z.discriminatedUnion("type", [
  ZChatHello,
  ZChatPresenceJoin,
  ZChatPresenceKey,
  ZChatPresenceLeave,
  ZChatServerMsg,
  ZChatAck,
  ZChatRoomClosed,
  ZChatErrorFrame,
]);

export type TChatServerFrame = z.infer<typeof ZChatServerFrame>;

/** UTF-8 byte length of a text frame (the size gate runs before JSON.parse). */
export function utf8ByteLength(value: string): number {
  return new TextEncoder().encode(value).length;
}

const ZLooseObject = z.record(z.string(), z.unknown());

/**
 * Classifies an over-limit `msg` payload before strict schema validation so the
 * error code is `TOO_LARGE` instead of `BAD_FRAME`. Malformed shapes return
 * false and fall through to the strict schema.
 */
export function isOversizedChatMsg(raw: unknown): boolean {
  const probe = ZLooseObject.safeParse(raw);
  if (!probe.success || probe.data.type !== "msg") {
    return false;
  }

  const plaintextBytes = probe.data.plaintextBytes;
  if (typeof plaintextBytes === "number" && plaintextBytes > CHAT_MAX_PLAINTEXT_BYTES) {
    return true;
  }

  const recipients = probe.data.to;
  if (!Array.isArray(recipients)) {
    return false;
  }
  if (recipients.length > CHAT_MAX_RECIPIENTS) {
    return true;
  }
  for (const recipient of recipients) {
    const entry = ZLooseObject.safeParse(recipient);
    if (!entry.success) {
      continue;
    }
    const ct = entry.data.ct;
    if (typeof ct !== "string") {
      continue;
    }
    const bytes = decodeBase64Url(ct);
    if (bytes !== null && bytes.length > CHAT_MAX_CIPHERTEXT_BYTES) {
      return true;
    }
  }
  return false;
}
