import * as Effect from "effect/Effect";
import * as Schema from "effect/Schema";
import { opt, request } from "./client";

const LoginSchema = Schema.Struct({
  state: Schema.String, // idle | starting | waiting_code | verifying | done | error
  url: opt(Schema.String),
  error: opt(Schema.String),
});
export type AgyLogin = Schema.Schema.Type<typeof LoginSchema>;

const StatusSchema = Schema.Struct({
  installed: Schema.Boolean,
  signed_in: Schema.Boolean,
  detail: opt(Schema.String),
  login: opt(LoginSchema),
});
export type AgyStatus = Schema.Schema.Type<typeof StatusSchema>;

/** Slow-ish (runs `agy models` on the hub box): fetch on demand, never poll. */
export const fetchAgy = request("GET", "/agents/agy", StatusSchema);
/** Cheap: poll while the login is starting or verifying. */
export const fetchAgyLogin = request("GET", "/agents/agy/login", LoginSchema);
export const startAgyLogin = request("POST", "/agents/agy/login", LoginSchema);
export const submitAgyCode = (code: string) => request("POST", "/agents/agy/code", LoginSchema, { code });
export const cancelAgyLogin = request("DELETE", "/agents/agy/login", Schema.Unknown);

const ModelSchema = Schema.Struct({
  id: Schema.String,
  upstream: opt(Schema.String),
  name: opt(Schema.String),
});

const ModelsSchema = Schema.Struct({
  configured: opt(Schema.Boolean),
  models: opt(Schema.NullOr(Schema.Array(ModelSchema))),
  added: opt(Schema.Number),
  removed: opt(Schema.Number),
});

export interface AgyModel {
  readonly id: string;
  readonly name: string | undefined;
}
export interface AgyModels {
  readonly configured: boolean;
  readonly models: ReadonlyArray<AgyModel>;
}

const toModels = (raw: Schema.Schema.Type<typeof ModelsSchema>): AgyModels => ({
  configured: raw.configured ?? false,
  models: (raw.models ?? []).map((m) => ({ id: m.id, name: m.name ?? undefined })),
});

/** 404 until the hub serves the endpoint. */
export const fetchAgyModels = request("GET", "/credentials/agy-models", ModelsSchema).pipe(Effect.map(toModels));
/** 502 {"error"} when agy is not signed in or the helper is down. */
export const refreshAgyModels = request("POST", "/credentials/agy-models", ModelsSchema).pipe(Effect.map(toModels));
