import { CHAT_RATE_BURST, CHAT_RATE_SUSTAINED, CHAT_RATE_WINDOW_MS } from "./chat-protocol";

/** Token bucket parameters; defaults match the contract (burst 10, ~2/s refill). */
export type TTokenBucketConfig = {
  readonly capacity: number;
  readonly refillTokens: number;
  readonly refillWindowMs: number;
};

export const CHAT_BUCKET_CONFIG: TTokenBucketConfig = {
  capacity: CHAT_RATE_BURST,
  refillTokens: CHAT_RATE_SUSTAINED,
  refillWindowMs: CHAT_RATE_WINDOW_MS,
};

/**
 * In-memory per-socket token bucket for the Durable Object frame path.
 * Deliberately not persisted: a simulated hibernation resets it, so it is
 * abuse friction, not a hard quota (design section 6.4). `now` is injected so
 * tests drive the clock.
 */
export class ChatTokenBucket {
  private tokens: number;
  private lastMs: number;

  constructor(
    private readonly config: TTokenBucketConfig,
    startMs: number,
  ) {
    this.tokens = config.capacity;
    this.lastMs = startMs;
  }

  /** Consumes one token; returns false when the bucket is empty. */
  consume(nowMs: number): boolean {
    const elapsed = Math.max(0, nowMs - this.lastMs);
    this.tokens = Math.min(
      this.config.capacity,
      this.tokens + (elapsed * this.config.refillTokens) / this.config.refillWindowMs,
    );
    this.lastMs = nowMs;
    if (this.tokens < 1) {
      return false;
    }
    this.tokens -= 1;
    return true;
  }
}
