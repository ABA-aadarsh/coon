import { SELF } from "cloudflare:test";
import {
  encodeBase64Url,
  type TChatKeyAnnounce,
  type TChatMsg,
  type TChatRecipient,
  type TChatServerFrame,
  ZChatServerFrame,
} from "../src/lib/chat-protocol";

/**
 * Test-only helpers shared by the chat API, WebSocket and Durable Object suites.
 * Everything here builds valid-shaped frame data; the server never verifies the
 * Ed25519 signatures, so random bytes are sufficient for relay behavior tests.
 */

export const CHAT_BASE = "https://coon.test";

export function randomBytes(length: number): Uint8Array {
  const bytes = new Uint8Array(length);
  crypto.getRandomValues(bytes);
  return bytes;
}

export function randomB64(length: number): string {
  return encodeBase64Url(randomBytes(length));
}

export function keyAnnounce(sid: string = randomB64(16)): TChatKeyAnnounce {
  return {
    v: 1,
    type: "key.announce",
    sid,
    hpkePub: randomB64(32),
    sigPub: randomB64(32),
    sig: randomB64(64),
  };
}

export function recipientsFor(userIds: readonly string[], ctBytes = 64): TChatRecipient[] {
  return [...userIds].sort().map((userId) => ({ userId, ct: randomB64(ctBytes) }));
}

export function makeMsg(
  to: readonly TChatRecipient[],
  sid: string,
  overrides: {
    readonly msgId?: string;
    readonly n?: number;
    readonly ts?: number;
    readonly plaintextBytes?: number;
    readonly sig?: string;
  } = {},
): TChatMsg {
  return {
    v: 1,
    type: "msg",
    msgId: overrides.msgId ?? randomB64(16),
    sid,
    n: overrides.n ?? 0,
    ts: overrides.ts ?? Date.now(),
    plaintextBytes: overrides.plaintextBytes ?? 32,
    to: [...to],
    sig: overrides.sig ?? randomB64(64),
  };
}

export function sleep(ms: number): Promise<void> {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

export async function waitUntil<T>(
  fn: () => T | undefined | null | false,
  label: string,
  timeoutMs = 2_000,
): Promise<T> {
  const deadline = Date.now() + timeoutMs;
  for (;;) {
    const value = fn();
    if (value !== undefined && value !== null && value !== false) {
      return value;
    }
    if (Date.now() > deadline) {
      throw new Error(`timed out waiting for ${label}`);
    }
    await sleep(5);
  }
}

export type TChatClient = {
  readonly ws: WebSocket;
  readonly frames: TChatServerFrame[];
  readonly raw: string[];
  readonly closes: Array<{ readonly code: number; readonly reason: string }>;
  nextFrame(
    predicate: (frame: TChatServerFrame) => boolean,
    label: string,
    timeoutMs?: number,
  ): Promise<TChatServerFrame>;
  waitClose(timeoutMs?: number): Promise<{ readonly code: number; readonly reason: string }>;
  send(frame: unknown): void;
  sendRaw(payload: string): void;
  sendBinary(payload: Uint8Array): void;
};

export function attachClient(response: Response): TChatClient {
  const ws = response.webSocket;
  if (ws === null || ws === undefined) {
    throw new Error("expected an upgrade response with a WebSocket");
  }

  const frames: TChatServerFrame[] = [];
  const raw: string[] = [];
  const closes: Array<{ readonly code: number; readonly reason: string }> = [];
  let cursor = 0;

  ws.addEventListener("message", (event) => {
    if (typeof event.data !== "string") {
      return;
    }
    raw.push(event.data);
    try {
      const parsed = ZChatServerFrame.safeParse(JSON.parse(event.data));
      if (parsed.success) {
        frames.push(parsed.data);
      }
    } catch {
      // malformed server frame: surfaced by raw assertions in the test
    }
  });
  ws.addEventListener("close", (event) => {
    closes.push({ code: event.code, reason: event.reason });
  });
  ws.accept();

  return {
    ws,
    frames,
    raw,
    closes,
    async nextFrame(predicate, label, timeoutMs = 2_000) {
      return await waitUntil(
        () => {
          for (let index = cursor; index < frames.length; index += 1) {
            const frame = frames[index];
            if (frame !== undefined && predicate(frame)) {
              cursor = index + 1;
              return frame;
            }
          }
          return undefined;
        },
        label,
        timeoutMs,
      );
    },
    async waitClose(timeoutMs = 2_000) {
      return await waitUntil(() => closes[0], "socket close", timeoutMs);
    },
    send(frame) {
      ws.send(JSON.stringify(frame));
    },
    sendRaw(payload) {
      ws.send(payload);
    },
    sendBinary(payload) {
      const buffer = new ArrayBuffer(payload.length);
      new Uint8Array(buffer).set(payload);
      ws.send(buffer);
    },
  };
}

export async function openWs(
  token: string,
  roomId: string,
  options: {
    readonly auth?: "bearer" | "cookie";
    readonly headers?: Readonly<Record<string, string>>;
  } = {},
): Promise<Response> {
  const headers: Record<string, string> = {
    Upgrade: "websocket",
    ...(options.headers ?? {}),
  };
  if ((options.auth ?? "bearer") === "cookie") {
    headers.Cookie = `coon_session=${token}`;
  } else {
    headers.Authorization = `Bearer ${token}`;
  }
  return await SELF.fetch(`${CHAT_BASE}/api/v1/chat/rooms/${roomId}/ws`, { headers });
}

/** Opens a socket and consumes its `hello` frame. */
export async function connectClient(
  token: string,
  roomId: string,
  options: {
    readonly auth?: "bearer" | "cookie";
    readonly headers?: Readonly<Record<string, string>>;
  } = {},
): Promise<{ readonly client: TChatClient; readonly response: Response }> {
  const response = await openWs(token, roomId, options);
  if (response.status !== 101) {
    throw new Error(`expected 101 upgrade, got ${response.status}`);
  }
  const client = attachClient(response);
  return { client, response };
}
