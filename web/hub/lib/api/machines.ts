import * as Schema from "effect/Schema";
import { opt, request } from "./client";

const CreatedSchema = Schema.Struct({
  id: Schema.String,
  name: opt(Schema.String),
  hint: Schema.String,
  key: Schema.String,
});
export type CreatedKey = Schema.Schema.Type<typeof CreatedSchema>;

export const createMachine = (name: string) => request("POST", "/access/machines", CreatedSchema, { name });

export const revokeMachine = (id: string) => request("DELETE", `/access/machines/${encodeURIComponent(id)}`, Schema.Unknown);
