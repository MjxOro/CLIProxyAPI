import * as Schema from "effect/Schema";
import { opt, request } from "./client";

const CreatedSchema = Schema.Struct({
  id: Schema.String,
  hint: Schema.String,
  base_url: opt(Schema.String),
});

export const addStencilKey = (key: string) => request("POST", "/credentials/stencil-keys", CreatedSchema, { key });

export const removeStencilKey = (id: string) => request("DELETE", `/credentials/stencil-keys/${encodeURIComponent(id)}`, Schema.Unknown);
