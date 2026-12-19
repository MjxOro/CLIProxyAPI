"use client";

import type { QuotaWindow } from "@/lib/api/hub";
import { splitWindows, toneOfUsage, windowLabel } from "@/lib/domain";
import { isSet, local, relative } from "@/lib/format";
import { Meter } from "./ui";

/** One quota window: label, % left, thin bar, reset time. */
export function QuotaWindowView({ win, now }: { readonly win: QuotaWindow; readonly now: number }) {
  const used = typeof win.used_percent === "number" ? Math.max(0, Math.min(100, win.used_percent)) : null;
  const exhausted = Boolean(win.exhausted);
  const tone = toneOfUsage(used, exhausted);
  const label = windowLabel(win);
  const value = used !== null ? used : exhausted ? 100 : 0;
  const left = used !== null ? Math.max(0, Math.round(100 - used)) : exhausted ? 0 : null;
  return (
    <div className="min-w-0">
      <div className="flex items-baseline justify-between gap-2 text-[12px]">
        <span className="truncate text-muted">{label}</span>
        <span className="tnum shrink-0 font-medium text-fg">
          {left !== null ? `${left}% left` : "no data"}
        </span>
      </div>
      <div className="mt-1">
        {used === null && !exhausted ? (
          <div className="h-1 rounded-full bg-bar" aria-label={`${label} has no data`} />
        ) : (
          <Meter value={value} tone={tone === "none" ? "ok" : tone} label={`${label} used`} />
        )}
      </div>
      {win.resets_at ? (
        <div className="tnum mt-1 truncate text-[11px] text-muted" title={local(win.resets_at)}>
          resets {relative(win.resets_at, now)}
        </div>
      ) : null}
    </div>
  );
}

type QuotaSubject = {
  readonly provider?: string | null;
  readonly quota_windows?: ReadonlyArray<QuotaWindow> | null;
  readonly quota_observed_at?: string | null;
  readonly quota_saved?: boolean | null;
  readonly quota_error?: string | null;
};

/** "as of 12m ago" / "saved before restart" — one muted line under bars. */
export function QuotaAsOf({ account, now }: { readonly account: QuotaSubject; readonly now: number }) {
  if (!isSet(account.quota_observed_at)) return null;
  return (
    <span className="text-[11px] text-muted" title={local(account.quota_observed_at)}>
      as of {relative(account.quota_observed_at, now)}
      {account.quota_saved ? " (saved)" : ""}
    </span>
  );
}

/** Compact quota strip for an account row: every window in a responsive grid. */
export function AccountQuotaStrip({ account, now }: { readonly account: QuotaSubject; readonly now: number }) {
  const { short, long, other } = splitWindows(account);
  const windows = [short, long, ...other].filter((w): w is QuotaWindow => Boolean(w));
  if (windows.length === 0) {
    return (
      <p className="text-[12px] text-muted">
        {account.provider === "agy-host"
          ? account.quota_error
            ? `Limits unavailable: ${account.quota_error}`
            : "Reading limits from agy on the box…"
          : account.quota_error
            ? `Limits unavailable: ${account.quota_error}`
            : "Limits appear after its next request"}
      </p>
    );
  }
  return (
    <div className="grid gap-x-5 gap-y-2 sm:grid-cols-2 lg:grid-cols-3">
      {windows.map((w) => (
        <QuotaWindowView key={w.name} win={w} now={now} />
      ))}
    </div>
  );
}
