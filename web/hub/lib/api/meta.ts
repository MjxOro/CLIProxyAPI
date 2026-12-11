import * as Schema from "effect/Schema";
import { opt, request } from "./client";

const CreatedSchema = Schema.Struct({
  id: Schema.String,
  hint: Schema.String,
  base_url: opt(Schema.String),
});

export const addMetaKey = (key: string) => request("POST", "/credentials/meta-keys", CreatedSchema, { key });

export const removeMetaKey = (id: string) => request("DELETE", `/credentials/meta-keys/${encodeURIComponent(id)}`, Schema.Unknown);
