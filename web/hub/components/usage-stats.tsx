"use client";

import type { Usage } from "@/lib/api/hub";
import { compact, percent } from "@/lib/format";
import { Stats } from "./ui";

/** Token and request totals since tracking started, as in the old hub page. */
export function UsageStats({ usage, extra = [] }: { readonly usage: Usage | null | undefined; readonly extra?: ReadonlyArray<readonly [string, string]> }) {
  const u = usage ?? {};
  const read = u.cache_read_tokens ?? 0;
  const total = read + (u.cache_write_tokens ?? 0) + (u.input_tokens ?? 0);
  return (
    <Stats
      items={[
        ["Requests", compact(u.requests) + (u.failures ? ` (${compact(u.failures)} failed)` : "")],
        ["Input / output", `${compact(u.input_tokens)} / ${compact(u.output_tokens)}`],
        ["Cache read / write", `${compact(u.cache_read_tokens)} / ${compact(u.cache_write_tokens)}`],
        ["Cache hit", percent(read, total)],
        ...extra,
      ]}
    />
  );
}
