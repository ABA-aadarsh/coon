import { describe, expect, it } from "vitest";
import {
  CHAT_ERROR_MESSAGES,
  CHAT_MAX_CIPHERTEXT_BYTES,
  chatErrorFrame,
  decodeBase64Url,
  encodeBase64Url,
  isOversizedChatMsg,
  utf8ByteLength,
  ZChatAck,
  ZChatClientFrame,
  ZChatClosedReason,
  ZChatErrorCode,
  ZChatErrorFrame,
  ZChatHello,
  ZChatKey,
  ZChatKeyAnnounce,
  ZChatMsg,
  ZChatPresenceJoin,
  ZChatPresenceKey,
  ZChatPresenceLeave,
  ZChatPresenceLeaveReason,
  ZChatRoomClosed,
  ZChatRoomRole,
  ZChatServerFrame,
  ZChatServerMsg,
} from "../src/lib/chat-protocol";
import { keyAnnounce, makeMsg, randomB64, randomBytes, recipientsFor } from "./chat-helpers";

const UUID_A = "11111111-1111-4111-8111-111111111111";
const UUID_B = "22222222-2222-4222-8222-222222222222";

describe("base64url helpers", () => {
  it("round-trips unpadded base64url and rejects non-canonical or invalid input", () => {
    const bytes = randomBytes(32);
    const encoded = encodeBase64Url(bytes);
    expect(encoded).toMatch(/^[A-Za-z0-9_-]{43}$/);
    expect(encoded).not.toContain("=");
    expect(decodeBase64Url(encoded)).toEqual(bytes);

    expect(decodeBase64Url("")).toBeNull();
    expect(decodeBase64Url("A")).toBeNull(); // length mod 4 == 1
    expect(decodeBase64Url("AA==")).toBeNull(); // padding is not allowed
    expect(decodeBase64Url("A+")).toBeNull(); // standard base64 alphabet
    expect(decodeBase64Url("A/")).toBeNull();
    expect(decodeBase64Url("AB")).toBeNull(); // non-zero trailing bits
    expect(decodeBase64Url("AA")).toEqual(new Uint8Array([0]));
  });

  it("counts UTF-8 bytes rather than UTF-16 code units", () => {
    expect(utf8ByteLength("abc")).toBe(3);
    expect(utf8ByteLength("é")).toBe(2);
    expect(utf8ByteLength("😀")).toBe(4);
  });
});

describe("key.announce schema", () => {
  it("accepts a valid announcement and exposes the key shape", () => {
    const frame = keyAnnounce();
    expect(ZChatKeyAnnounce.parse(frame)).toEqual(frame);
    expect(
      ZChatKey.parse({
        sid: frame.sid,
        hpkePub: frame.hpkePub,
        sigPub: frame.sigPub,
        sig: frame.sig,
      }),
    ).toBeDefined();
    expect(ZChatClientFrame.parse(frame)).toEqual(frame);
  });

  it("rejects unknown keys, bad alphabet, padding and wrong byte lengths", () => {
    const valid = keyAnnounce();
    expect(ZChatKeyAnnounce.safeParse({ ...valid, from: UUID_A }).success).toBe(false);
    expect(ZChatKeyAnnounce.safeParse({ ...valid, sid: "short" }).success).toBe(false);
    expect(ZChatKeyAnnounce.safeParse({ ...valid, hpkePub: randomB64(31) }).success).toBe(false);
    expect(ZChatKeyAnnounce.safeParse({ ...valid, sigPub: randomB64(31) }).success).toBe(false);
    expect(ZChatKeyAnnounce.safeParse({ ...valid, sig: randomB64(63) }).success).toBe(false);
    expect(ZChatKeyAnnounce.safeParse({ ...valid, sig: `${valid.sig}=` }).success).toBe(false);
    expect(
      ZChatKeyAnnounce.safeParse({ ...valid, sid: `${valid.sid.slice(0, -1)}+` }).success,
    ).toBe(false);
    expect(ZChatKeyAnnounce.safeParse({ ...valid, v: 2 }).success).toBe(false);
    expect(ZChatKeyAnnounce.safeParse({ ...valid, type: "msg" }).success).toBe(false);
  });
});

describe("msg schema", () => {
  function validMsg() {
    return makeMsg(recipientsFor([UUID_A]), randomB64(16));
  }

  it("accepts a valid message and multi-recipient sorted messages", () => {
    const single = validMsg();
    expect(ZChatMsg.parse(single)).toEqual(single);
    expect(ZChatClientFrame.parse(single)).toEqual(single);

    const two = makeMsg(recipientsFor([UUID_B, UUID_A]), randomB64(16));
    expect(two.to.map((recipient) => recipient.userId)).toEqual([UUID_A, UUID_B]);
    expect(ZChatMsg.parse(two)).toEqual(two);
  });

  it("rejects unknown keys, unsorted or duplicate recipients, self size rules and bad numbers", () => {
    const valid = validMsg();
    expect(ZChatMsg.safeParse({ ...valid, from: UUID_A }).success).toBe(false);
    expect(ZChatMsg.safeParse({ ...valid, to: [] }).success).toBe(false);

    const unsorted = makeMsg(
      [
        { userId: UUID_B, ct: randomB64(64) },
        { userId: UUID_A, ct: randomB64(64) },
      ],
      randomB64(16),
    );
    expect(ZChatMsg.safeParse(unsorted).success).toBe(false);

    const duplicate = makeMsg(
      [
        { userId: UUID_A, ct: randomB64(64) },
        { userId: UUID_A, ct: randomB64(64) },
      ],
      randomB64(16),
    );
    expect(ZChatMsg.safeParse(duplicate).success).toBe(false);

    const withExtraRecipientKey = {
      ...validMsg(),
      to: [{ userId: UUID_A, ct: randomB64(64), extra: 1 }],
    };
    expect(ZChatMsg.safeParse(withExtraRecipientKey).success).toBe(false);

    const tooMany = makeMsg(
      Array.from({ length: 8 }, (_, index) => ({
        userId: `0000000${index}-0000-4000-8000-000000000000`,
        ct: randomB64(64),
      })),
      randomB64(16),
    );
    expect(ZChatMsg.safeParse(tooMany).success).toBe(false);

    expect(ZChatMsg.safeParse(makeMsg(recipientsFor([UUID_A], 47), randomB64(16))).success).toBe(
      false,
    );
    expect(
      ZChatMsg.safeParse(
        makeMsg(recipientsFor([UUID_A], CHAT_MAX_CIPHERTEXT_BYTES + 1), randomB64(16)),
      ).success,
    ).toBe(false);
    expect(
      ZChatMsg.safeParse(makeMsg(recipientsFor([UUID_A], CHAT_MAX_CIPHERTEXT_BYTES), randomB64(16)))
        .success,
    ).toBe(true);

    expect(ZChatMsg.safeParse({ ...valid, plaintextBytes: -1 }).success).toBe(false);
    expect(ZChatMsg.safeParse({ ...valid, plaintextBytes: 8193 }).success).toBe(false);
    expect(ZChatMsg.safeParse({ ...valid, plaintextBytes: 1.5 }).success).toBe(false);
    expect(ZChatMsg.safeParse({ ...valid, n: -1 }).success).toBe(false);
    expect(ZChatMsg.safeParse({ ...valid, n: 1.5 }).success).toBe(false);
    expect(ZChatMsg.safeParse({ ...valid, n: Number.MAX_SAFE_INTEGER + 1 }).success).toBe(false);
    expect(ZChatMsg.safeParse({ ...valid, ts: -1 }).success).toBe(false);
    expect(ZChatMsg.safeParse({ ...valid, msgId: randomB64(15) }).success).toBe(false);
    expect(ZChatMsg.safeParse({ ...valid, sid: randomB64(15) }).success).toBe(false);
    expect(ZChatMsg.safeParse({ ...valid, sig: randomB64(63) }).success).toBe(false);
    expect(ZChatMsg.safeParse({ ...valid, type: "other" }).success).toBe(false);
  });
});

describe("isOversizedChatMsg", () => {
  const valid = () => makeMsg(recipientsFor([UUID_A]), randomB64(16));

  it("classifies over-limit msg payloads without classifying malformed shapes", () => {
    expect(isOversizedChatMsg(valid())).toBe(false);
    expect(isOversizedChatMsg({ ...valid(), plaintextBytes: 8193 })).toBe(true);

    const eight = Array.from({ length: 8 }, (_, index) => ({
      userId: `0000000${index}-0000-4000-8000-000000000000`,
      ct: randomB64(64),
    }));
    expect(isOversizedChatMsg({ ...valid(), to: eight })).toBe(true);
    expect(isOversizedChatMsg({ ...valid(), to: [{ userId: UUID_A, ct: randomB64(8241) }] })).toBe(
      true,
    );
    expect(isOversizedChatMsg({ ...valid(), to: [{ userId: UUID_A, ct: randomB64(8240) }] })).toBe(
      false,
    );

    expect(isOversizedChatMsg({ ...valid(), to: "nope" })).toBe(false);
    expect(isOversizedChatMsg({ ...valid(), to: "not-array" })).toBe(false);
    expect(isOversizedChatMsg({ ...valid(), to: ["not-object"] })).toBe(false);
    expect(isOversizedChatMsg({ ...valid(), to: [{ userId: UUID_A, ct: 42 }] })).toBe(false);
    expect(isOversizedChatMsg({ ...valid(), to: [{ userId: UUID_A, ct: "!!!" }] })).toBe(false);
    expect(isOversizedChatMsg({ ...valid(), type: "key.announce" })).toBe(false);
    expect(isOversizedChatMsg({ v: 1, type: "msg", plaintextBytes: "x" })).toBe(false);
    expect(isOversizedChatMsg("string")).toBe(false);
    expect(isOversizedChatMsg(null)).toBe(false);
    expect(isOversizedChatMsg([])).toBe(false);
  });
});

describe("error frames", () => {
  it("builds fixed envelopes with no payload and optional ref", () => {
    for (const code of ZChatErrorCode.options) {
      const frame = chatErrorFrame(code);
      expect(ZChatErrorFrame.parse(frame)).toEqual(frame);
      expect(frame.message).toBe(CHAT_ERROR_MESSAGES[code]);
      expect(frame.v).toBe(1);
    }

    const withRef = chatErrorFrame("RECIPIENT_UNAVAILABLE", "msg-ref");
    expect(withRef.ref).toBe("msg-ref");
    expect(ZChatErrorFrame.safeParse({ ...withRef, extra: true }).success).toBe(false);
    expect(ZChatServerFrame.parse(withRef)).toEqual(withRef);
  });
});

describe("server frame schemas", () => {
  it("parses every server frame type", () => {
    const key = {
      sid: randomB64(16),
      hpkePub: randomB64(32),
      sigPub: randomB64(32),
      sig: randomB64(64),
    };
    const hello = {
      v: 1 as const,
      type: "hello" as const,
      roomId: UUID_A,
      expiresAt: 123,
      you: { userId: UUID_A, name: "A", role: "creator" as const, connId: "c1" },
      members: [{ userId: UUID_B, name: "B", role: "member" as const, connId: "c2", key }],
      maxPlaintextBytes: 8192,
      maxMembers: 8,
    };
    expect(ZChatHello.parse(hello)).toEqual(hello);
    expect(ZChatServerFrame.parse(hello)).toEqual(hello);

    const join = {
      v: 1 as const,
      type: "presence.join" as const,
      member: { userId: UUID_B, name: "B", role: "member" as const, connId: "c2" },
    };
    expect(ZChatPresenceJoin.parse(join)).toEqual(join);
    expect(ZChatServerFrame.parse(join)).toEqual(join);

    const presenceKey = {
      v: 1 as const,
      type: "presence.key" as const,
      userId: UUID_B,
      connId: "c2",
      key,
    };
    expect(ZChatPresenceKey.parse(presenceKey)).toEqual(presenceKey);
    expect(ZChatServerFrame.parse(presenceKey)).toEqual(presenceKey);

    for (const reason of ZChatPresenceLeaveReason.options) {
      const leave = {
        v: 1 as const,
        type: "presence.leave" as const,
        userId: UUID_B,
        connId: "c2",
        reason,
      };
      expect(ZChatPresenceLeave.parse(leave)).toEqual(leave);
      expect(ZChatServerFrame.parse(leave)).toEqual(leave);
    }

    const msg = {
      v: 1 as const,
      type: "msg" as const,
      from: UUID_A,
      fromConnId: "c1",
      msgId: randomB64(16),
      sid: randomB64(16),
      n: 1,
      ts: 2,
      plaintextBytes: 10,
      to: recipientsFor([UUID_B]),
      sig: randomB64(64),
      at: 3,
    };
    expect(ZChatServerMsg.parse(msg)).toEqual(msg);
    expect(ZChatServerFrame.parse(msg)).toEqual(msg);

    const ack = { v: 1 as const, type: "ack" as const, msgId: randomB64(16), at: 4 };
    expect(ZChatAck.parse(ack)).toEqual(ack);
    expect(ZChatServerFrame.parse(ack)).toEqual(ack);

    for (const reason of ZChatClosedReason.options) {
      const closed = { v: 1 as const, type: "room.closed" as const, reason };
      expect(ZChatRoomClosed.parse(closed)).toEqual(closed);
      expect(ZChatServerFrame.parse(closed)).toEqual(closed);
    }

    expect(ZChatRoomRole.options).toEqual(["creator", "member"]);
    expect(ZChatKey.parse(key)).toEqual(key);
  });
});
