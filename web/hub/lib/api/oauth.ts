import * as Schema from "effect/Schema";
import { opt, request } from "./client";

const AuthUrlSchema = Schema.Struct({
  url: Schema.String,
  state: Schema.String,
  flow: opt(Schema.String),
  user_code: opt(Schema.String),
});
export type AuthUrl = Schema.Schema.Type<typeof AuthUrlSchema>;

const StatusSchema = Schema.Struct({
  status: Schema.String, // wait | ok | error
  error: opt(Schema.String),
  adoption_error: opt(Schema.String),
  verification_error: opt(Schema.String),
});
export type OAuthStatus = Schema.Schema.Type<typeof StatusSchema>;

export const startAuth = (provider: string, name?: string) => {
  const query = new URLSearchParams({ provider });
  if (name) query.set("name", name);
  return request("GET", `/oauth/auth-url?${query.toString()}`, AuthUrlSchema);
};

export const submitCallback = (redirectUrl: string) =>
  request("POST", "/oauth/callback", Schema.Unknown, { redirect_url: redirectUrl });

/** Finishes a sign-in whose provider shows a code instead of redirecting (Google for agy). */
export const submitCode = (state: string, code: string) => request("POST", "/oauth/callback", Schema.Unknown, { state, code });

export const pollStatus = (state: string) => request("GET", `/oauth/status?state=${encodeURIComponent(state)}`, StatusSchema);

export const cancelSession = (state: string) => request("DELETE", `/oauth/session?state=${encodeURIComponent(state)}`, Schema.Unknown);
