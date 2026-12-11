import * as Schema from "effect/Schema";
import { opt, request } from "./client";

const CreatedSchema = Schema.Struct({
  id: Schema.String,
  hint: Schema.String,
  base_url: opt(Schema.String),
});

export const addVercelKey = (key: string) => request("POST", "/credentials/vercel-keys", CreatedSchema, { key });

export const removeVercelKey = (id: string) => request("DELETE", `/credentials/vercel-keys/${encodeURIComponent(id)}`, Schema.Unknown);
