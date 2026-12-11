import * as Data from "effect/Data";

/** 401/403: the management key is missing, wrong, or remote management is disabled. */
export class Unauthorized extends Data.TaggedError("Unauthorized")<{
  readonly status: number;
  readonly message: string;
}> {}

/** fetch itself failed (offline, DNS, aborted, body unreadable). */
export class NetworkError extends Data.TaggedError("NetworkError")<{
  readonly message: string;
}> {}

/** The server answered with a non-2xx status other than 401/403. */
export class HttpError extends Data.TaggedError("HttpError")<{
  readonly status: number;
  readonly message: string;
}> {}

/** The response body did not match the expected schema. */
export class DecodeError extends Data.TaggedError("DecodeError")<{
  readonly path: string;
  readonly message: string;
}> {}

export type ApiError = Unauthorized | NetworkError | HttpError | DecodeError;

export const isNotFound = (error: ApiError | undefined): boolean => error?._tag === "HttpError" && error.status === 404;
