import * as Effect from "effect/Effect";
import * as Result from "effect/Result";
import * as Schema from "effect/Schema";
import { getKey } from "./auth";
import { DecodeError, HttpError, NetworkError, Unauthorized, type ApiError } from "./errors";

export const BASE = "/v8/management";

/** Optional on the wire: absent, undefined or null all decode to "not present". */
export const opt = <S extends Schema.Constraint>(schema: S) => Schema.optional(Schema.NullOr(schema));

/** Slices the Go side may serialize as null. */
export const list = <S extends Schema.Constraint>(item: S) => Schema.optional(Schema.NullOr(Schema.Array(item)));

const messageOf = (payload: unknown, status: number): string => {
  if (typeof payload === "object" && payload !== null && "error" in payload && typeof payload.error === "string" && payload.error) {
    return payload.error;
  }
  return `HTTP ${status}`;
};

/**
 * One management API call. The Authorization header is sent only when a key was entered; behind the
 * Google gate the reverse proxy authorizes requests instead. The body is decoded with `schema`.
 */
export const request = <A>(
  method: "GET" | "POST" | "PUT" | "DELETE",
  path: string,
  schema: Schema.Decoder<A>,
  body?: unknown,
): Effect.Effect<A, ApiError> =>
  Effect.gen(function* () {
    const headers: Record<string, string> = { "Content-Type": "application/json" };
    const key = getKey();
    if (key) headers.Authorization = `Bearer ${key}`;

    const response = yield* Effect.tryPromise({
      try: (signal) =>
        fetch(BASE + path, { method, headers, cache: "no-store", signal, body: body === undefined ? undefined : JSON.stringify(body) }),
      catch: (cause) => new NetworkError({ message: cause instanceof Error ? cause.message : "request failed" }),
    });
    const text = yield* Effect.tryPromise({
      try: () => response.text(),
      catch: (cause) => new NetworkError({ message: cause instanceof Error ? cause.message : "could not read response" }),
    });

    let payload: unknown = undefined;
    if (text) {
      try {
        payload = JSON.parse(text);
      } catch {
        payload = undefined; // non-JSON error pages fall back to "HTTP <status>"
      }
    }

    if (!response.ok) {
      const message = messageOf(payload, response.status);
      if (response.status === 401 || response.status === 403) {
        return yield* new Unauthorized({ status: response.status, message });
      }
      return yield* new HttpError({ status: response.status, message });
    }

    return yield* Schema.decodeUnknownEffect(schema)(payload).pipe(
      Effect.mapError((issue) => new DecodeError({ path: `${method} ${path}`, message: issue.message })),
    );
  });

/** Runs an effect to a plain Result so React code never deals with thrown failures. */
export const run = <A>(effect: Effect.Effect<A, ApiError>): Promise<Result.Result<A, ApiError>> =>
  Effect.runPromise(Effect.result(effect));

export const errorMessage = (error: ApiError): string => {
  switch (error._tag) {
    case "Unauthorized":
      return error.message === "remote management disabled"
        ? `${error.message}: set management.allow-remote: true on the hub.`
        : error.message;
    case "NetworkError":
      return error.message;
    case "HttpError":
      return error.message;
    case "DecodeError":
      return `Unexpected response from ${error.path}`;
  }
};
