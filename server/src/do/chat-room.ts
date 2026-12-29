import { DurableObject } from "cloudflare:workers";
import { z } from "zod";
import { getClient } from "../db/client";
import type { TWorkerEnv } from "../env";
import { CHAT_BUCKET_CONFIG, ChatTokenBucket } from "../lib/chat-bucket";
import {
  CHAT_BAD_FRAME_LIMIT,
  CHAT_CLOSE_BAD_FRAME,
  CHAT_CLOSE_REMOVED,
  CHAT_CLOSE_REPLACED,
  CHAT_CLOSE_ROOM,
  CHAT_CLOSE_VERSION,
  CHAT_MAX_FRAME_BYTES,
  CHAT_MAX_MEMBERS,
  CHAT_MEMBER_CACHE_MS,
  CHAT_PROTOCOL_VERSION,
  chatErrorFrame,
  isOversizedChatMsg,
  type TChatClosedReason,
  type TChatErrorCode,
  type TChatHello,
  type TChatHelloMember,
  type TChatKey,
  type TChatMsg,
  type TChatPresenceJoin,
  type TChatPresenceKey,
  type TChatPresenceLeave,
  type TChatRoomClosed,
  type TChatServerMsg,
  utf8ByteLength,
  ZChatClientFrame,
  ZChatClosedReason,
  ZChatKey,
  ZChatRoomRole,
} from "../lib/chat-protocol";
import { loadRoomMemberIds, purgeRoom } from "../lib/chat-rooms";
import { ZId } from "../types";

/**
 * One SQLite-backed Durable Object per chat room (plans/sprint-2 design 5-7).
 *
 * It holds only live sockets and per-socket attachments (identity, expiry,
 * announced public keys, bad-frame counter). No message, ciphertext, private
 * key, or history is ever written to DO storage: the only durable object state
 * is the single expiry alarm. Room/roster metadata lives in D1 and is cached in
 * memory for at most 5 seconds, invalidated by Worker calls.
 */

export const ZChatSocketAttachment = z
  .object({
    userId: ZId,
    name: z.string(),
    role: ZChatRoomRole,
    connId: z.string(),
    sessionExpiresAt: z.number(),
    roomExpiresAt: z.number(),
    roomId: z.string(),
    badFrames: z.number(),
    key: ZChatKey.nullable(),
    silent: z.boolean(),
  })
  .strict();

export type TChatSocketAttachment = z.infer<typeof ZChatSocketAttachment>;

const ZInternalIdentity = z.object({
  roomId: ZId,
  userId: ZId,
  name: z.string(),
  role: ZChatRoomRole,
  sessionExpiresAt: z.number().int(),
  roomExpiresAt: z.number().int(),
});

type TInternalIdentity = z.infer<typeof ZInternalIdentity>;

const ZArmRequest = z.object({ expiresAt: z.number().int() });

const ZCloseRequest = z.object({ reason: ZChatClosedReason });

const ZCloseUserRequest = z.object({ userId: ZId });

const ZExtendRequest = z.object({ expiresAt: z.number().int() });

const ZLooseObject = z.record(z.string(), z.unknown());

interface TSocketEntry {
  readonly ws: WebSocket;
  readonly att: TChatSocketAttachment;
}

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "content-type": "application/json" },
  });
}

function sendFrame(ws: WebSocket, frame: unknown): boolean {
  try {
    ws.send(JSON.stringify(frame));
    return true;
  } catch {
    return false;
  }
}

function closeSocket(ws: WebSocket, code: number, reason: string): void {
  try {
    ws.close(code, reason);
  } catch {
    // Already closed or unsendable on this socket: nothing left to do.
  }
}

/** Explicit close reply for `compatibility_date = 2025-01-01` hibernation sockets. */
function replyClose(ws: WebSocket, code: number, reason: string): void {
  const sendable =
    code >= 1000 &&
    code <= 4999 &&
    code !== 1004 &&
    code !== 1005 &&
    code !== 1006 &&
    code !== 1015;
  try {
    if (sendable) {
      ws.close(code, reason);
    } else {
      ws.close();
    }
  } catch {
    // The peer is already gone; the runtime tears the socket down.
  }
}

function readAttachment(ws: WebSocket): TChatSocketAttachment | null {
  let raw: unknown;
  try {
    raw = ws.deserializeAttachment();
  } catch {
    return null;
  }
  const parsed = ZChatSocketAttachment.safeParse(raw);
  return parsed.success ? parsed.data : null;
}

function headerName(value: string | null): string | null {
  if (value === null) {
    return null;
  }
  try {
    return decodeURIComponent(value);
  } catch {
    return value;
  }
}

function parseInternalIdentity(request: Request): TInternalIdentity | null {
  const parsed = ZInternalIdentity.safeParse({
    roomId: request.headers.get("X-Coon-Room-Id"),
    userId: request.headers.get("X-Coon-User-Id"),
    name: headerName(request.headers.get("X-Coon-User-Name")),
    role: request.headers.get("X-Coon-User-Role"),
    sessionExpiresAt: Number(request.headers.get("X-Coon-Session-Expires-At")),
    roomExpiresAt: Number(request.headers.get("X-Coon-Room-Expires-At")),
  });
  return parsed.success ? parsed.data : null;
}

export class ChatRoom extends DurableObject<TWorkerEnv> {
  private readonly roomId: string;
  private memberCache: { readonly userIds: Set<string>; readonly loadedAt: number } | undefined;
  private readonly buckets = new Map<string, ChatTokenBucket>();

  constructor(ctx: DurableObjectState, env: TWorkerEnv) {
    super(ctx, env);
    this.roomId = ctx.id.name ?? "";
  }

  // -------------------------------------------------------------------------
  // Worker -> DO internal operations
  // -------------------------------------------------------------------------

  override async fetch(request: Request): Promise<Response> {
    const url = new URL(request.url);
    if (request.method === "POST" && url.pathname === "/internal/arm") {
      return await this.handleArm(request);
    }
    if (request.method === "POST" && url.pathname === "/internal/extend") {
      return await this.handleExtend(request);
    }
    if (request.method === "POST" && url.pathname === "/internal/invalidate") {
      this.memberCache = undefined;
      return jsonResponse({ ok: true });
    }
    if (request.method === "POST" && url.pathname === "/internal/close-user") {
      return await this.handleCloseUser(request);
    }
    if (request.method === "POST" && url.pathname === "/internal/close") {
      return await this.handleClose(request);
    }
    if (request.method === "GET" && url.pathname === "/ws") {
      return await this.handleUpgrade(request);
    }
    return new Response("not found", { status: 404 });
  }

  private async handleArm(request: Request): Promise<Response> {
    const parsed = ZArmRequest.safeParse(await readJson(request));
    if (!parsed.success) {
      return new Response("bad request", { status: 400 });
    }
    await this.ctx.storage.setAlarm(parsed.data.expiresAt);
    return jsonResponse({ ok: true });
  }

  private async handleExtend(request: Request): Promise<Response> {
    const parsed = ZExtendRequest.safeParse(await readJson(request));
    if (!parsed.success) {
      return new Response("bad request", { status: 400 });
    }
    await this.ctx.storage.setAlarm(parsed.data.expiresAt);
    for (const entry of this.sockets()) {
      entry.att.roomExpiresAt = parsed.data.expiresAt;
      try {
        entry.ws.serializeAttachment(entry.att);
      } catch {
        // Socket closed during the update; its attachment dies with it.
      }
    }
    return jsonResponse({ ok: true });
  }

  private async handleCloseUser(request: Request): Promise<Response> {
    const parsed = ZCloseUserRequest.safeParse(await readJson(request));
    if (!parsed.success) {
      return new Response("bad request", { status: 400 });
    }
    this.memberCache = undefined;
    const targets = this.sockets().filter((entry) => entry.att.userId === parsed.data.userId);
    const others = this.sockets().filter((entry) => entry.att.userId !== parsed.data.userId);
    for (const target of targets) {
      const leave: TChatPresenceLeave = {
        v: CHAT_PROTOCOL_VERSION,
        type: "presence.leave",
        userId: target.att.userId,
        connId: target.att.connId,
        reason: "removed",
      };
      for (const other of others) {
        sendFrame(other.ws, leave);
      }
      this.silence(target.ws, target.att);
      closeSocket(target.ws, CHAT_CLOSE_REMOVED, "removed");
    }
    return jsonResponse({ ok: true });
  }

  private async handleClose(request: Request): Promise<Response> {
    const parsed = ZCloseRequest.safeParse(await readJson(request));
    if (!parsed.success) {
      return new Response("bad request", { status: 400 });
    }
    try {
      await this.cleanupRoom(parsed.data.reason);
      return jsonResponse({ ok: true });
    } catch {
      console.log(
        JSON.stringify({ event: "chat_room_cleanup_failed", reason: parsed.data.reason }),
      );
      return jsonResponse({ ok: false }, 500);
    }
  }

  // -------------------------------------------------------------------------
  // WebSocket upgrade (internal identity already checked by the Worker)
  // -------------------------------------------------------------------------

  private async handleUpgrade(request: Request): Promise<Response> {
    if ((request.headers.get("Upgrade") ?? "").toLowerCase() !== "websocket") {
      return new Response("expected websocket", { status: 426 });
    }
    const identity = parseInternalIdentity(request);
    if (identity === null || identity.roomId !== this.roomId) {
      return new Response("bad identity", { status: 400 });
    }

    const now = Date.now();
    if (identity.roomExpiresAt <= now || identity.sessionExpiresAt <= now) {
      return new Response("room unavailable", { status: 404 });
    }

    const members = await this.currentMemberIds();
    if (!members.has(identity.userId)) {
      return new Response("room unavailable", { status: 404 });
    }
    if (members.size > CHAT_MAX_MEMBERS) {
      return new Response("room full", { status: 503 });
    }

    const pair = new WebSocketPair();
    const client = pair[0];
    const server = pair[1];

    // One socket per user: replace any existing connection for this user.
    for (const existing of this.sockets()) {
      if (existing.att.userId !== identity.userId) {
        continue;
      }
      const leave: TChatPresenceLeave = {
        v: CHAT_PROTOCOL_VERSION,
        type: "presence.leave",
        userId: existing.att.userId,
        connId: existing.att.connId,
        reason: "replaced",
      };
      for (const other of this.sockets()) {
        if (other.att.userId !== identity.userId) {
          sendFrame(other.ws, leave);
        }
      }
      this.silence(existing.ws, existing.att);
      closeSocket(existing.ws, CHAT_CLOSE_REPLACED, "replaced");
    }

    const attachment: TChatSocketAttachment = {
      userId: identity.userId,
      name: identity.name,
      role: identity.role,
      connId: crypto.randomUUID(),
      sessionExpiresAt: identity.sessionExpiresAt,
      roomExpiresAt: identity.roomExpiresAt,
      roomId: identity.roomId,
      badFrames: 0,
      key: null,
      silent: false,
    };

    this.ctx.acceptWebSocket(server);
    server.serializeAttachment(attachment);

    const membersSnapshot: TChatHelloMember[] = this.sockets()
      .filter((entry) => entry.ws !== server)
      .map((entry) => this.helloMember(entry.att));

    const hello: TChatHello = {
      v: CHAT_PROTOCOL_VERSION,
      type: "hello",
      roomId: identity.roomId,
      expiresAt: identity.roomExpiresAt,
      you: {
        userId: identity.userId,
        name: identity.name,
        role: identity.role,
        connId: attachment.connId,
      },
      members: membersSnapshot,
      maxPlaintextBytes: 8192,
      maxMembers: CHAT_MAX_MEMBERS,
    };
    sendFrame(server, hello);

    const join: TChatPresenceJoin = {
      v: CHAT_PROTOCOL_VERSION,
      type: "presence.join",
      member: {
        userId: attachment.userId,
        name: attachment.name,
        role: attachment.role,
        connId: attachment.connId,
      },
    };
    for (const other of this.sockets()) {
      if (other.ws !== server) {
        sendFrame(other.ws, join);
      }
    }

    return new Response(null, { status: 101, webSocket: client });
  }

  private helloMember(att: TChatSocketAttachment): TChatHelloMember {
    if (att.key === null) {
      return { userId: att.userId, name: att.name, role: att.role, connId: att.connId };
    }
    return {
      userId: att.userId,
      name: att.name,
      role: att.role,
      connId: att.connId,
      key: att.key,
    };
  }

  // -------------------------------------------------------------------------
  // Hibernation WebSocket handlers
  // -------------------------------------------------------------------------

  override async webSocketMessage(ws: WebSocket, message: string | ArrayBuffer): Promise<void> {
    try {
      await this.processFrame(ws, message);
    } catch {
      // A frame-dependent exception must never reach the generic error handler
      // and never be logged with frame content (design section 5.9).
      const att = readAttachment(ws);
      if (att !== null) {
        this.rejectFrame(ws, att, "INTERNAL_ERROR");
      }
    }
  }

  private async processFrame(ws: WebSocket, message: string | ArrayBuffer): Promise<void> {
    const att = readAttachment(ws);
    if (att === null) {
      closeSocket(ws, CHAT_CLOSE_BAD_FRAME, "bad frame");
      return;
    }

    const now = Date.now();

    // Expiry is checked on every incoming frame, whichever deadline is first.
    if (att.roomExpiresAt <= now) {
      const closed: TChatRoomClosed = {
        v: CHAT_PROTOCOL_VERSION,
        type: "room.closed",
        reason: "expired",
      };
      sendFrame(ws, closed);
      this.silence(ws, att);
      closeSocket(ws, CHAT_CLOSE_ROOM, "expired");
      return;
    }
    if (att.sessionExpiresAt <= now) {
      sendFrame(ws, chatErrorFrame("ROOM_CLOSED"));
      this.silence(ws, att);
      closeSocket(ws, CHAT_CLOSE_ROOM, "session expired");
      return;
    }

    // Per-socket in-memory token bucket (resets on hibernation by design).
    let bucket = this.buckets.get(att.connId);
    if (bucket === undefined) {
      bucket = new ChatTokenBucket(CHAT_BUCKET_CONFIG, now);
      this.buckets.set(att.connId, bucket);
    }
    if (!bucket.consume(now)) {
      sendFrame(ws, chatErrorFrame("RATE_LIMITED"));
      this.logRejected("RATE_LIMITED");
      this.silence(ws, att);
      closeSocket(ws, CHAT_CLOSE_BAD_FRAME, "rate limited");
      return;
    }

    // D1 membership recheck (cache <= 5 seconds, invalidated by Worker calls).
    const members = await this.currentMemberIds();
    if (!members.has(att.userId)) {
      sendFrame(ws, chatErrorFrame("NOT_A_MEMBER"));
      this.logRejected("NOT_A_MEMBER");
      this.silence(ws, att);
      closeSocket(ws, CHAT_CLOSE_REMOVED, "not a member");
      return;
    }

    // Size gate first, before JSON.parse; binary frames are rejected.
    if (typeof message !== "string") {
      this.rejectFrame(ws, att, "BAD_FRAME");
      return;
    }
    if (utf8ByteLength(message) > CHAT_MAX_FRAME_BYTES) {
      this.rejectFrame(ws, att, "TOO_LARGE");
      return;
    }

    let parsedRaw: unknown;
    try {
      parsedRaw = JSON.parse(message);
    } catch {
      this.rejectFrame(ws, att, "BAD_FRAME");
      return;
    }

    const probe = ZLooseObject.safeParse(parsedRaw);
    if (!probe.success) {
      this.rejectFrame(ws, att, "BAD_FRAME");
      return;
    }
    if (probe.data.v !== CHAT_PROTOCOL_VERSION) {
      sendFrame(ws, chatErrorFrame("UNSUPPORTED_VERSION"));
      this.logRejected("UNSUPPORTED_VERSION");
      this.silence(ws, att);
      closeSocket(ws, CHAT_CLOSE_VERSION, "unsupported version");
      return;
    }

    const parsedFrame = ZChatClientFrame.safeParse(parsedRaw);
    if (!parsedFrame.success) {
      // Over-limit msg payloads get TOO_LARGE; malformed shapes are BAD_FRAME.
      const code: TChatErrorCode = isOversizedChatMsg(parsedRaw) ? "TOO_LARGE" : "BAD_FRAME";
      this.rejectFrame(ws, att, code);
      return;
    }

    const frame = parsedFrame.data;
    if (frame.type === "key.announce") {
      if (att.key !== null) {
        this.rejectFrame(ws, att, "BAD_FRAME");
        return;
      }
      // Recorded unverified by design: clients verify the Ed25519 signature.
      const key: TChatKey = {
        sid: frame.sid,
        hpkePub: frame.hpkePub,
        sigPub: frame.sigPub,
        sig: frame.sig,
      };
      att.key = key;
      ws.serializeAttachment(att);

      const frameKey: TChatPresenceKey = {
        v: CHAT_PROTOCOL_VERSION,
        type: "presence.key",
        userId: att.userId,
        connId: att.connId,
        key,
      };
      for (const other of this.sockets()) {
        if (other.ws !== ws) {
          sendFrame(other.ws, frameKey);
        }
      }
      return;
    }

    await this.relayMessage(ws, att, frame);
  }

  private async relayMessage(
    ws: WebSocket,
    att: TChatSocketAttachment,
    frame: TChatMsg,
  ): Promise<void> {
    if (att.key === null || att.key.sid !== frame.sid) {
      this.rejectFrame(ws, att, "BAD_FRAME", frame.msgId);
      return;
    }
    if (frame.to.some((recipient) => recipient.userId === att.userId)) {
      this.rejectFrame(ws, att, "BAD_FRAME", frame.msgId);
      return;
    }

    const members = await this.currentMemberIds();
    const byUser = new Map<string, TSocketEntry>();
    for (const entry of this.sockets()) {
      if (entry.att.key !== null) {
        byUser.set(entry.att.userId, entry);
      }
    }

    const targets: TSocketEntry[] = [];
    for (const recipient of frame.to) {
      if (!members.has(recipient.userId)) {
        this.rejectFrame(ws, att, "RECIPIENT_UNAVAILABLE", frame.msgId);
        return;
      }
      const target = byUser.get(recipient.userId);
      if (target === undefined || target.ws === ws) {
        this.rejectFrame(ws, att, "RECIPIENT_UNAVAILABLE", frame.msgId);
        return;
      }
      targets.push(target);
    }

    const at = Date.now();
    const relayed: TChatServerMsg = {
      v: CHAT_PROTOCOL_VERSION,
      type: "msg",
      from: att.userId,
      fromConnId: att.connId,
      msgId: frame.msgId,
      sid: frame.sid,
      n: frame.n,
      ts: frame.ts,
      plaintextBytes: frame.plaintextBytes,
      to: frame.to,
      sig: frame.sig,
      at,
    };

    // Fan out to every listed recipient still open; never store the frame.
    for (const target of targets) {
      sendFrame(target.ws, relayed);
    }

    sendFrame(ws, {
      v: CHAT_PROTOCOL_VERSION,
      type: "ack",
      msgId: frame.msgId,
      at,
    });
  }

  override async webSocketClose(
    ws: WebSocket,
    code: number,
    reason: string,
    _wasClean: boolean,
  ): Promise<void> {
    // Explicit close reply required on compatibility_date 2025-01-01.
    replyClose(ws, code, reason);
    const att = readAttachment(ws);
    if (att === null) {
      return;
    }
    this.buckets.delete(att.connId);
    if (att.silent) {
      return;
    }
    att.silent = true;
    try {
      ws.serializeAttachment(att);
    } catch {
      // Socket is already closing; its attachment is discarded with it.
    }
    const leave: TChatPresenceLeave = {
      v: CHAT_PROTOCOL_VERSION,
      type: "presence.leave",
      userId: att.userId,
      connId: att.connId,
      reason: "left",
    };
    for (const other of this.sockets()) {
      if (other.ws !== ws && other.att.userId !== att.userId) {
        sendFrame(other.ws, leave);
      }
    }
  }

  override async webSocketError(ws: WebSocket, _error: unknown): Promise<void> {
    console.log(JSON.stringify({ event: "chat_ws_error" }));
    const att = readAttachment(ws);
    if (att !== null) {
      this.buckets.delete(att.connId);
      this.silence(ws, att);
    }
    closeSocket(ws, CHAT_CLOSE_BAD_FRAME, "socket error");
  }

  // -------------------------------------------------------------------------
  // Expiry alarm + cleanup
  // -------------------------------------------------------------------------

  override async alarm(): Promise<void> {
    try {
      await this.cleanupRoom("expired");
    } catch {
      console.log(JSON.stringify({ event: "chat_room_cleanup_failed", reason: "expired" }));
      // Rethrow so the platform retries the alarm; cleanup is idempotent.
      throw new Error("chat room cleanup failed");
    }
  }

  /**
   * Idempotent destruction: broadcast `room.closed`, close sockets 4001, purge
   * D1 members+room in one batch, delete the alarm explicitly, then deleteAll.
   * A D1 failure throws before the alarm is deleted so the alarm retries.
   */
  private async cleanupRoom(reason: TChatClosedReason): Promise<void> {
    const sockets = this.ctx.getWebSockets();
    const closed: TChatRoomClosed = {
      v: CHAT_PROTOCOL_VERSION,
      type: "room.closed",
      reason,
    };
    for (const ws of sockets) {
      const att = readAttachment(ws);
      if (att !== null) {
        this.silence(ws, att);
      }
      sendFrame(ws, closed);
      closeSocket(ws, CHAT_CLOSE_ROOM, reason === "expired" ? "expired" : "closed");
    }

    await purgeRoom(getClient(this.env.DB), this.roomId);

    // compatibility_date 2025-01-01: deleteAll() alone does not clear the alarm.
    await this.ctx.storage.deleteAlarm();
    await this.ctx.storage.deleteAll();

    this.memberCache = undefined;
    this.buckets.clear();
    console.log(
      JSON.stringify({ event: "chat_room_closed", reason, socketsClosed: sockets.length }),
    );
  }

  // -------------------------------------------------------------------------
  // Helpers
  // -------------------------------------------------------------------------

  private sockets(): TSocketEntry[] {
    const entries: TSocketEntry[] = [];
    for (const ws of this.ctx.getWebSockets()) {
      const att = readAttachment(ws);
      if (att === null || att.silent) {
        continue;
      }
      entries.push({ ws, att });
    }
    return entries;
  }

  private silence(ws: WebSocket, att: TChatSocketAttachment): void {
    if (att.silent) {
      return;
    }
    att.silent = true;
    try {
      ws.serializeAttachment(att);
    } catch {
      // Closing socket; the runtime discards the attachment.
    }
  }

  private rejectFrame(
    ws: WebSocket,
    att: TChatSocketAttachment,
    code: TChatErrorCode,
    ref?: string,
  ): void {
    sendFrame(ws, chatErrorFrame(code, ref));
    this.logRejected(code);
    att.badFrames += 1;
    if (att.badFrames >= CHAT_BAD_FRAME_LIMIT) {
      this.silence(ws, att);
      closeSocket(ws, CHAT_CLOSE_BAD_FRAME, "bad frame");
      return;
    }
    try {
      ws.serializeAttachment(att);
    } catch {
      // Socket already gone.
    }
  }

  private logRejected(code: TChatErrorCode): void {
    // Event name and fixed code only — never frame content.
    console.log(JSON.stringify({ event: "chat_frame_rejected", code }));
  }

  private async currentMemberIds(): Promise<Set<string>> {
    const now = Date.now();
    if (this.memberCache !== undefined && now - this.memberCache.loadedAt < CHAT_MEMBER_CACHE_MS) {
      return this.memberCache.userIds;
    }
    const ids = await loadRoomMemberIds(getClient(this.env.DB), this.roomId);
    this.memberCache = { userIds: new Set(ids), loadedAt: now };
    return this.memberCache.userIds;
  }
}

async function readJson(request: Request): Promise<unknown> {
  try {
    return await request.json();
  } catch {
    return undefined;
  }
}
