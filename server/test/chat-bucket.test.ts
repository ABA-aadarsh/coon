import { describe, expect, it } from "vitest";
import { CHAT_BUCKET_CONFIG, ChatTokenBucket } from "../src/lib/chat-bucket";
import {
  CHAT_RATE_BURST,
  CHAT_RATE_SUSTAINED,
  CHAT_RATE_WINDOW_MS,
} from "../src/lib/chat-protocol";

describe("ChatTokenBucket", () => {
  it("matches the contract defaults: burst 10, sustained 20 per 10 seconds", () => {
    expect(CHAT_BUCKET_CONFIG).toEqual({
      capacity: CHAT_RATE_BURST,
      refillTokens: CHAT_RATE_SUSTAINED,
      refillWindowMs: CHAT_RATE_WINDOW_MS,
    });
    expect(CHAT_RATE_BURST).toBe(10);
    expect(CHAT_RATE_SUSTAINED).toBe(20);
    expect(CHAT_RATE_WINDOW_MS).toBe(10_000);
  });

  it("allows a burst of capacity then denies until tokens refill", () => {
    const bucket = new ChatTokenBucket(CHAT_BUCKET_CONFIG, 1_000);
    for (let hit = 0; hit < CHAT_RATE_BURST; hit += 1) {
      expect(bucket.consume(1_000)).toBe(true);
    }
    expect(bucket.consume(1_000)).toBe(false);

    // 500 ms refills 20/10000 * 500 = 1 token.
    expect(bucket.consume(1_500)).toBe(true);
    expect(bucket.consume(1_500)).toBe(false);
  });

  it("caps refill at capacity and ignores clock rollback", () => {
    const bucket = new ChatTokenBucket(CHAT_BUCKET_CONFIG, 0);
    expect(bucket.consume(60_000)).toBe(true); // refill clamps to capacity, then consumes one
    for (let hit = 0; hit < CHAT_RATE_BURST - 1; hit += 1) {
      expect(bucket.consume(60_000)).toBe(true);
    }
    expect(bucket.consume(60_000)).toBe(false);

    const rewound = new ChatTokenBucket(CHAT_BUCKET_CONFIG, 10_000);
    expect(rewound.consume(10_000)).toBe(true);
    expect(rewound.consume(9_000)).toBe(true);
  });

  it("resets on a fresh instance (simulated hibernation)", () => {
    const first = new ChatTokenBucket(CHAT_BUCKET_CONFIG, 0);
    for (let hit = 0; hit < CHAT_RATE_BURST; hit += 1) {
      first.consume(0);
    }
    expect(first.consume(0)).toBe(false);

    const fresh = new ChatTokenBucket(CHAT_BUCKET_CONFIG, 0);
    expect(fresh.consume(0)).toBe(true);
  });

  it("supports custom parameters", () => {
    const bucket = new ChatTokenBucket({ capacity: 2, refillTokens: 1, refillWindowMs: 1_000 }, 0);
    expect(bucket.consume(0)).toBe(true);
    expect(bucket.consume(0)).toBe(true);
    expect(bucket.consume(0)).toBe(false);
    expect(bucket.consume(1_000)).toBe(true);
  });
});
