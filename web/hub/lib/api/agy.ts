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
