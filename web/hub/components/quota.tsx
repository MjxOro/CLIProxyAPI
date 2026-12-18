"use client";

import type { Account, CompatProvider, FireworksKey, GeminiKey, MetaKey, QuotaWindow, VercelKey } from "@/lib/api/hub";
import { accountTitle, healthOf, splitWindows, toneOfUsage, windowLabel } from "@/lib/domain";
import { isSet, local, relative } from "@/lib/format";
import { UsageLine } from "./usage-stats";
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

/** "as of 12m ago (saved before restart)" under the bars. */
export function QuotaAsOf({ account, now }: { readonly account: Account; readonly now: number }) {
  if (!isSet(account.quota_observed_at)) return null;
  return (
    <p className="text-xs text-muted" title={local(account.quota_observed_at)}>
      as of {relative(account.quota_observed_at, now)}
      {account.quota_saved ? " (saved before restart)" : ""}
    </p>
  );
}

const GRID = "md:grid-cols-[minmax(0,1.1fr)_minmax(0,1fr)_minmax(0,1fr)]";

/** Every account's short (5-hour) and long (weekly) window side by side. */
export function QuotaMatrix({
  accounts,
  geminiKeys,
  metaKeys,
  vercelKeys,
  fireworksKeys,
  compatProviders = [],
  now,
}: {
  readonly accounts: ReadonlyArray<Account>;
  readonly geminiKeys: ReadonlyArray<GeminiKey>;
  readonly metaKeys: ReadonlyArray<MetaKey>;
  readonly vercelKeys: ReadonlyArray<VercelKey>;
  readonly fireworksKeys: ReadonlyArray<FireworksKey>;
  readonly compatProviders?: ReadonlyArray<CompatProvider>;
  readonly now: number;
}) {
  return (
    <div className="overflow-hidden rounded-xl border border-line bg-surface">
      <div className={`hidden gap-4 border-b border-line bg-surface-2 px-4 py-2 text-xs font-semibold uppercase tracking-wider text-muted md:grid ${GRID}`}>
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
            <li key={account.id} className="px-4 py-3">
              <div className={`grid gap-3 md:items-center md:gap-4 ${GRID}`}>
                <div className="flex min-w-0 items-start justify-between gap-2">
                  <div className="min-w-0">
                    <div className="break-words font-semibold">{accountTitle(account)}</div>
                    <div className="text-xs text-muted">{account.provider}</div>
                  </div>
                  <Pill tone={health.tone}>{health.label}</Pill>
                </div>
                {none ? (
                  <p className="text-sm text-muted md:col-span-2">
                    {account.provider === "agy-host"
                      ? account.quota_error
                        ? `Limits unavailable: ${account.quota_error}`
                        : "Reading limits from agy on the hub box…"
                      : "No limit data yet: appears after its next request"}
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
              </div>
              {none ? null : (
                <div className="mt-1 md:pl-[calc(34%+1rem)]">
                  <QuotaAsOf account={account} now={now} />
                </div>
              )}
              <div className="mt-2 text-xs text-muted">
                <UsageLine usage={account.token_usage} now={now} />
              </div>
            </li>
          );
        })}
        {geminiKeys.map((key) => (
          <li key={key.id} className="px-4 py-3">
            <div className={`grid gap-1 md:items-center md:gap-4 ${GRID}`}>
              <div className="min-w-0">
                <div className="break-all font-semibold">{key.hint}</div>
                <div className="text-xs text-muted">gemini · API key</div>
              </div>
              <p className="text-sm text-muted md:col-span-2">Pay per token: no limits</p>
            </div>
            <div className="mt-2 text-xs text-muted">
              <UsageLine usage={key.token_usage} now={now} />
            </div>
          </li>
        ))}
        {metaKeys.map((key) => (
          <li key={key.id} className="px-4 py-3">
            <div className={`grid gap-1 md:items-center md:gap-4 ${GRID}`}>
              <div className="min-w-0">
                <div className="break-all font-semibold">{key.hint}</div>
                <div className="text-xs text-muted">meta · API key</div>
              </div>
              <p className="text-sm text-muted md:col-span-2">Pay per token: Meta Muse models</p>
            </div>
            <div className="mt-2 text-xs text-muted">
              <UsageLine usage={key.token_usage} now={now} />
            </div>
          </li>
        ))}
        {vercelKeys.map((key) => (
          <li key={key.id} className="px-4 py-3">
            <div className={`grid gap-1 md:items-center md:gap-4 ${GRID}`}>
              <div className="min-w-0">
                <div className="break-all font-semibold">{key.hint}</div>
                <div className="text-xs text-muted">vercel · API key</div>
              </div>
              <p className="text-sm text-muted md:col-span-2">Pay per token: Vercel AI Gateway (vercel/*)</p>
            </div>
            <div className="mt-2 text-xs text-muted">
              <UsageLine usage={key.token_usage} now={now} />
            </div>
          </li>
        ))}
        {fireworksKeys.map((key) => (
          <li key={key.id} className="px-4 py-3">
            <div className={`grid gap-1 md:items-center md:gap-4 ${GRID}`}>
              <div className="min-w-0">
                <div className="break-all font-semibold">{key.hint}</div>
                <div className="text-xs text-muted">fireworks · API key</div>
              </div>
              <p className="text-sm text-muted md:col-span-2">Pay per token: Fireworks AI (fireworks/*)</p>
            </div>
            <div className="mt-2 text-xs text-muted">
              <UsageLine usage={key.token_usage} now={now} />
            </div>
          </li>
        ))}
        {compatProviders.map((provider) => (
          <li key={provider.id} className="px-4 py-3">
            <div className={`grid gap-1 md:items-center md:gap-4 ${GRID}`}>
              <div className="min-w-0">
                <div className="break-words font-semibold">{provider.name}</div>
                <div className="text-xs text-muted">
                  openai-compatible · {provider.keys ?? 0} {(provider.keys ?? 0) === 1 ? "key" : "keys"}
                </div>
              </div>
              <p className="text-sm text-muted md:col-span-2">Pay per token: {provider.base_url || "OpenAI-compatible provider"}</p>
            </div>
            <div className="mt-2 text-xs text-muted">
              <UsageLine usage={provider.token_usage} now={now} />
            </div>
          </li>
        ))}
      </ul>
    </div>
  );
}
