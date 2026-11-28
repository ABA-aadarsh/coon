import type { ErrorHandler, NotFoundHandler } from "hono";
import type { ContentfulStatusCode } from "hono/utils/http-status";
import { z } from "zod";

/** Complete v1 error code list — plans/01-standards.md. */
export const ZErrorCode = z.enum([
  "UNAUTHORIZED",
  "FORBIDDEN",
  "SLOT_NOT_FOUND",
  "SUB_MISMATCH",
  "VALIDATION",
  "NOT_FOUND",
  "CONFLICT",
  "RATE_LIMITED",
  "OAUTH_FAILED",
  "BAD_STATE",
  "SERVER_ERROR",
]);

export type TErrorCode = z.infer<typeof ZErrorCode>;

export const ZErrorDetails = z.record(z.string(), z.unknown());

export type TErrorDetails = z.infer<typeof ZErrorDetails>;

/** Every API error (status >= 400) is exactly this shape. */
export const ZErrorEnvelope = z.object({
  error: z.object({
    code: ZErrorCode,
    message: z.string(),
    details: ZErrorDetails.optional(),
  }),
});

export type TErrorEnvelope = z.infer<typeof ZErrorEnvelope>;

/** Code -> HTTP status, fixed by the spec. */
export const ERROR_STATUS: Readonly<Record<TErrorCode, ContentfulStatusCode>> = {
  UNAUTHORIZED: 401,
  FORBIDDEN: 403,
  SLOT_NOT_FOUND: 403,
  SUB_MISMATCH: 403,
  VALIDATION: 422,
  NOT_FOUND: 404,
  CONFLICT: 409,
  RATE_LIMITED: 429,
  OAUTH_FAILED: 400,
  BAD_STATE: 400,
  SERVER_ERROR: 500,
};

/**
 * Builds the error envelope. `message` is a short human sentence with no
 * secrets and no env values; `details` is endpoint-specific and zod-validated
 * by the caller.
 */
export function errorResponse(
  code: TErrorCode,
  message: string,
  details?: TErrorDetails,
): TErrorEnvelope {
  const envelope: TErrorEnvelope = { error: { code, message } };
  if (details !== undefined) {
    envelope.error.details = details;
  }
  return envelope;
}

/** Generic 404 for unknown routes, including trailing-slash variants. */
export const notFoundHandler: NotFoundHandler = (c) =>
  c.json(errorResponse("NOT_FOUND", "not found"), ERROR_STATUS.NOT_FOUND);

/**
 * Last-resort error handler. Internals stay in the log, never in the response.
 */
export const jsonErrorHandler: ErrorHandler = (err, c) => {
  const name = err instanceof Error ? err.name : "UnknownError";
  const message = err instanceof Error ? err.message : String(err);
  console.error(JSON.stringify({ event: "unhandled_error", name, message }));
  return c.json(errorResponse("SERVER_ERROR", "internal server error"), ERROR_STATUS.SERVER_ERROR);
};
