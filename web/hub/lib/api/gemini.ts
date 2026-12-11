import * as Schema from "effect/Schema";
import { request } from "./client";

const CreatedSchema = Schema.Struct({ id: Schema.String, hint: Schema.String });

export const addGeminiKey = (key: string) => request("POST", "/credentials/gemini-keys", CreatedSchema, { key });

export const removeGeminiKey = (id: string) => request("DELETE", `/credentials/gemini-keys/${encodeURIComponent(id)}`, Schema.Unknown);
