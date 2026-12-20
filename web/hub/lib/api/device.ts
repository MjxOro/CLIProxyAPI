import * as Schema from "effect/Schema";
import { opt, request } from "./client";

const DeviceLookupSchema = Schema.Struct({
  user_code: Schema.String,
  state: Schema.String,
  name: opt(Schema.String),
  expires_at: opt(Schema.String),
});
export type DeviceLoginLookup = Schema.Schema.Type<typeof DeviceLookupSchema>;

export const lookupDevice = (userCode: string) =>
  request("GET", `/access/device/${encodeURIComponent(userCode)}`, DeviceLookupSchema);

export const approveDevice = (userCode: string, name: string) =>
  request("POST", "/access/device/approve", Schema.Unknown, { user_code: userCode, name });

export const denyDevice = (userCode: string) =>
  request("POST", "/access/device/deny", Schema.Unknown, { user_code: userCode });
