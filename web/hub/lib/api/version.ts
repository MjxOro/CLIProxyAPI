import * as Effect from "effect/Effect";
import * as Schema from "effect/Schema";
import { DecodeError, HttpError, NetworkError, type ApiError } from "./errors";

/** The build this page was compiled from; scripts/export.ts writes the deployed one to version.json. */
export const RUNNING_BUILD = process.env.NEXT_PUBLIC_HUB_BUILD_ID ?? "";

const VERSION_URL = "/hub/version.json";

const DeployedVersion = Schema.Struct({ build: Schema.String });

/** The build the hub serves now. A missing file (dev server, older hub) is an HttpError 404. */
export const deployedBuild: Effect.Effect<string, ApiError> = Effect.gen(function* () {
  const response = yield* Effect.tryPromise({
    try: (signal) => fetch(VERSION_URL, { cache: "no-store", signal }),
    catch: (cause) => new NetworkError({ message: cause instanceof Error ? cause.message : "request failed" }),
  });
  if (!response.ok) {
    return yield* new HttpError({ status: response.status, message: `HTTP ${response.status}` });
  }
  const payload = yield* Effect.tryPromise({
    try: () => response.json() as Promise<unknown>,
    catch: () => new DecodeError({ path: `GET ${VERSION_URL}`, message: "not JSON" }),
  });
  const version = yield* Schema.decodeUnknownEffect(DeployedVersion)(payload).pipe(
    Effect.mapError((issue) => new DecodeError({ path: `GET ${VERSION_URL}`, message: issue.message })),
  );
  return version.build;
});
