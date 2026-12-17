import * as Schema from "effect/Schema";
import { opt, request } from "./client";

const CreatedSchema = Schema.Struct({
  id: Schema.String,
  hint: Schema.String,
  base_url: opt(Schema.String),
});

export const addFireworksKey = (key: string) => request("POST", "/credentials/fireworks-keys", CreatedSchema, { key });

export const removeFireworksKey = (id: string) => request("DELETE", `/credentials/fireworks-keys/${encodeURIComponent(id)}`, Schema.Unknown);
