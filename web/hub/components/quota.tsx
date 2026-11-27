"use client";

import type { Account, QuotaWindow } from "@/lib/api/hub";
import { accountTitle, healthOf, splitWindows, toneOfUsage, windowLabel } from "@/lib/domain";
import { local, relative } from "@/lib/format";
import { Meter, Pill } from "./ui";

export function QuotaWindowView({ win, now }: { readonly win: QuotaWindow; readonly now: number }) {
  const used = typeof win.used_percent === "number" ? Math.max(0, Math.min(100, win.used_percent)) : null;
  const exhausted = Boolean(win.exhausted);
  const tone = toneOfUsage(used, exhausted);
  const label = windowLabel(win);
  const value = used !== null ? used : exhausted ? 100 : 0;
  const text = used !== null ? `${Math.round(used)}% used` : exhausted ? "used up" : "no data";
  return (
    <div className="min-w-0">
      <div className="flex items-baseline justify-between gap-2 text-sm">
        <span className="font-medium">{label}</span>
        <span className="font-semibold tabular-nums">{text}</span>
      </div>
      <div className="mt-1.5">
        <Meter value={value} tone={tone === "none" ? "ok" : tone} label={`${label} used`} />
      </div>
      {win.resets_at ? (
        <div className="mt-1 text-xs text-muted" title={local(win.resets_at)}>
          resets {relative(win.resets_at, now)} · {local(win.resets_at)}
        </div>
      ) : null}
    </div>
  );
}

/** Every account's short (5-hour) and long (weekly) window side by side. */
export function QuotaMatrix({ accounts, now }: { readonly accounts: ReadonlyArray<Account>; readonly now: number }) {
  return (
    <div className="overflow-hidden rounded-xl border border-line bg-surface">
      <div className="hidden grid-cols-[minmax(0,1.1fr)_minmax(0,1fr)_minmax(0,1fr)] gap-4 border-b border-line bg-surface-2 px-4 py-2 text-xs font-semibold uppercase tracking-wider text-muted md:grid">
        <span>Account</span>
        <span>5-hour window</span>
        <span>Weekly window</span>
      </div>
      <ul className="divide-y divide-line">
        {accounts.map((account) => {
          const { short, long, other } = splitWindows(account);
          const health = healthOf(account.health);
          const none = !short && !long && other.length === 0;
          return (
            <li key={account.id} className="grid gap-3 px-4 py-3 md:grid-cols-[minmax(0,1.1fr)_minmax(0,1fr)_minmax(0,1fr)] md:items-center md:gap-4">
              <div className="flex min-w-0 items-start justify-between gap-2">
                <div className="min-w-0">
                  <div className="break-words font-semibold">{accountTitle(account)}</div>
                  <div className="text-xs text-muted">{account.provider}</div>
                </div>
                <Pill tone={health.tone}>{health.label}</Pill>
              </div>
              {none ? (
                <p className="text-sm text-muted md:col-span-2">
                  {["claude", "codex"].includes(account.provider) ? "Limits appear after this account serves a request." : "No limit data for this provider."}
                </p>
              ) : (
                <>
                  <div>{short ? <QuotaWindowView win={short} now={now} /> : <span className="text-sm text-muted">–</span>}</div>
                  <div className="grid gap-3">
                    {long ? <QuotaWindowView win={long} now={now} /> : <span className="text-sm text-muted">–</span>}
                    {other.map((w) => (
                      <QuotaWindowView key={w.name} win={w} now={now} />
                    ))}
                  </div>
                </>
              )}
            </li>
          );
        })}
      </ul>
    </div>
  );
}
