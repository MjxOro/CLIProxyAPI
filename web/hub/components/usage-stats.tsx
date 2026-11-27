"use client";

import { relative } from "@/lib/format";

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

/** One-line usage summary under a quota row. */
export function UsageLine({ usage, now }: { readonly usage: Usage | null | undefined; readonly now: number }) {
  const u = usage ?? {};
  const read = u.cache_read_tokens ?? 0;
  const total = read + (u.cache_write_tokens ?? 0) + (u.input_tokens ?? 0);
  const parts = [
    `${compact(u.requests)} requests${u.failures ? ` (${compact(u.failures)} failed)` : ""}`,
    `in/out ${compact(u.input_tokens)} / ${compact(u.output_tokens)}`,
    `cache r/w ${compact(u.cache_read_tokens)} / ${compact(u.cache_write_tokens)}`,
    `cache hit ${percent(read, total)}`,
    `last request ${u.last_request_at ? relative(u.last_request_at, now) : "never"}`,
  ];
  return <p>{parts.join(" · ")}</p>;
}
