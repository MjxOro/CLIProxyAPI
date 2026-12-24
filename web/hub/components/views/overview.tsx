"use client";

import Link from "next/link";
import { ChevronRight, TriangleAlert } from "lucide-react";
import type { FireworksKey, StencilKey, Usage } from "@/lib/api/hub";
import { useNow } from "@/lib/hooks/useNow";
import { useHubData } from "@/lib/hub-context";
import { href } from "@/lib/route";
import { accountTitle, healthOf, needsSignIn, PROVIDER_LOGIN } from "@/lib/domain";
import { compact, percent, relative } from "@/lib/format";
import { FireworksPlanUsage } from "../fireworks-usage";
import { ProviderLinks } from "../provider-links";
import {
  billingMonthsElapsed,
  computePlanValue,
  estimateAccountCost,
  estimateUsageCost,
  formatCacheSaved,
  formatEstimate,
  formatSignedUSD,
  formatUSD,
  resolvePlanPrice,
  summarizeEstimates,
  summarizeSavings,
  type CostEstimate,
  type PlanPriceMeta,
  type PlanValue,
} from "@/lib/pricing";
import { useFlow } from "../flow";
import { AccountQuotaStrip, QuotaAsOf } from "../quota";
import { Button, Empty, Meter, Metric, PageHeading, Panel, StatusDot } from "../ui";

function PlanValueLine({ estimate, planValue }: { readonly estimate: CostEstimate; readonly planValue: PlanValue }) {
  const saved = estimate.cacheSaved ?? 0;
  return (
    <div className="tnum mt-1.5 flex flex-wrap items-center gap-x-2 gap-y-0.5 pl-3.5 text-[11px] text-muted">
      <span>API-equiv. <span className="font-medium text-fg">{formatEstimate(estimate)}</span></span>
      {planValue.netSavedUsd !== null ? (
        <span className={planValue.netSavedUsd >= 0 ? "text-ok" : "text-bad"}>
          {planValue.priceSource === "estimated" ? "est. " : ""}plan net {formatSignedUSD(planValue.netSavedUsd)}
        </span>
      ) : (
        <span>plan fee not set</span>
      )}
      {planValue.priceSource === "estimated" && planValue.priceBasis ? (
        <span title="Rough monthly fee inferred from the provider and plan label; set the real fee on Accounts.">
          {planValue.priceBasis}
        </span>
      ) : null}
      {saved > 0 ? <span className="text-ok">cache saved {formatCacheSaved(estimate)}</span> : null}
      {estimate.status !== "unavailable" && estimate.partial ? (
        <span title="Some usage rows have no model name and are excluded.">partial</span>
      ) : null}
      <span title="Estimated at public API list prices from token usage; not your subscription bill.">
        list price · not billed
      </span>
    </div>
  );
}

function StencilSubscription({ account, now, months }: { readonly account: StencilKey; readonly now: number; readonly months: number }) {
  const health = healthOf(account.health ?? "ok");
  const estimate = estimateAccountCost(account.token_usage, "stencil");
  const resolved = resolvePlanPrice(account.plan_price_usd, {
    provider: "stencil",
    planName: account.plan_name,
    planStatus: account.plan_status,
    planExempt: account.plan_exempt,
    healthDetail: account.health_detail,
  });
  const planValue = computePlanValue(estimate, account.plan_price_usd, months, {
    estimatedMonthlyPriceUsd: resolved.monthlyUsd,
    priceBasis: resolved.basis,
  });
  const hasUsage = (account.token_usage?.requests ?? 0) > 0;
  return (
    <li className="px-4 py-3">
      <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1">
        <div className="flex min-w-0 items-center gap-2">
          <StatusDot tone={health.tone} />
          <span className="break-all font-medium">{account.hint}</span>
          <span className="shrink-0 text-[12px] text-muted">
            {account.plan_name ?? "OMP Pass"}
            {account.plan_status ? ` · ${account.plan_status}` : ""}
          </span>
        </div>
        <div className="flex shrink-0 items-center gap-3 text-[11px] text-muted">
          {health.tone !== "ok" ? <StatusDot tone={health.tone} label={health.label} /> : null}
          <QuotaAsOf account={account} now={now} />
          <ProviderLinks provider="stencil" />
        </div>
      </div>
      {account.health_detail ? <p className="mt-1 pl-3.5 text-[12px] text-warn">{account.health_detail}</p> : null}
      <div className="mt-2 pl-3.5">
        <AccountQuotaStrip account={account} now={now} />
      </div>
      {account.plan_exempt ? <p className="mt-1 pl-3.5 text-[11px] text-muted">Usage on this account is not metered.</p> : null}
      {hasUsage && estimate.status !== "unavailable" ? <PlanValueLine estimate={estimate} planValue={planValue} /> : null}
    </li>
  );
}

function FireworksSubscription({ account, now, months }: { readonly account: FireworksKey; readonly now: number; readonly months: number }) {
  const health = healthOf(account.health ?? "ok");
  const estimate = estimateAccountCost(account.token_usage, "fireworks");
  const resolved = resolvePlanPrice(account.plan_price_usd, {
    provider: "fireworks",
    planName: account.plan_name,
    planStatus: account.plan_status,
    healthDetail: account.health_detail,
  });
  const planValue = computePlanValue(estimate, account.plan_price_usd, months, {
    estimatedMonthlyPriceUsd: resolved.monthlyUsd,
    priceBasis: resolved.basis,
  });
  const hasUsage = (account.token_usage?.requests ?? 0) > 0;
  return (
    <li className="px-4 py-3">
      <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1">
        <div className="flex min-w-0 items-center gap-2">
          <StatusDot tone={health.tone} />
          <span className="break-all font-medium">{account.hint}</span>
          <span className="shrink-0 text-[12px] text-muted">
            Fireworks Nexus{account.plan_name ? ` · ${account.plan_name}` : ""}
            {account.plan_status ? ` · ${account.plan_status}` : ""}
          </span>
        </div>
        <div className="flex shrink-0 items-center gap-3 text-[11px] text-muted">
          {health.tone !== "ok" ? <StatusDot tone={health.tone} label={health.label} /> : null}
          <ProviderLinks provider="fireworks" />
        </div>
      </div>
      {account.base_url ? <p className="mt-1 break-all pl-3.5 text-[12px] text-muted">{account.base_url}</p> : null}
      {account.health_detail ? <p className="mt-1 pl-3.5 text-[12px] text-warn">{account.health_detail}</p> : null}
      <FireworksPlanUsage entry={account} />
      {hasUsage && estimate.status !== "unavailable" ? <PlanValueLine estimate={estimate} planValue={planValue} /> : null}
    </li>
  );
}

export function OverviewView() {
  const hub = useHubData();
  const { start } = useFlow();
  const now = useNow(15_000);
  const urgent = hub.accounts.filter(needsSignIn);
  const stencilLimited = hub.stencilKeys.filter(
    (k) => k.health === "limited" || (k.quota_windows ?? []).some((w) => w.exhausted),
  );
  const healthy =
    hub.accounts.filter((a) => a.health === "ok").length +
    hub.stencilKeys.filter((k) => (k.health ?? "ok") === "ok").length +
    hub.fireworksKeys.filter((k) => (k.health ?? "ok") === "ok").length;
  const limited = [
    ...hub.accounts.filter((a) => a.health === "limited" || (a.quota_windows ?? []).some((w) => w.exhausted)),
    ...stencilLimited,
  ];
  const nextReset = limited
    .flatMap((a) => (a.quota_windows ?? []).filter((w) => w.exhausted && w.resets_at).map((w) => new Date(w.resets_at as string).getTime()))
    .filter((t) => Number.isFinite(t))
    .sort((a, b) => a - b)[0];

  let requests = 0;
  let failures = 0;
  let input = 0;
  let output = 0;
  let read = 0;
  let write = 0;
  if (hub.totals) {
    requests = hub.totals.requests ?? 0;
    failures = hub.totals.failures ?? 0;
    input = hub.totals.input_tokens ?? 0;
    output = hub.totals.output_tokens ?? 0;
    read = hub.totals.cache_read_tokens ?? 0;
    write = hub.totals.cache_write_tokens ?? 0;
  } else {
    const usages: ReadonlyArray<Usage | null | undefined> = [
      ...hub.accounts.map((a) => a.token_usage),
      ...hub.geminiKeys.map((k) => k.token_usage),
      ...hub.metaKeys.map((k) => k.token_usage),
      ...hub.vercelKeys.map((k) => k.token_usage),
      ...hub.fireworksKeys.map((k) => k.token_usage),
      ...hub.stencilKeys.map((k) => k.token_usage),
      ...hub.compatProviders.map((p) => p.token_usage),
    ];
    for (const u of usages) {
      requests += u?.requests ?? 0;
      failures += u?.failures ?? 0;
      input += u?.input_tokens ?? 0;
      output += u?.output_tokens ?? 0;
      read += u?.cache_read_tokens ?? 0;
      write += u?.cache_write_tokens ?? 0;
    }
  }

  const months = billingMonthsElapsed(hub.trackingStartedAt, now);
  const payPerUse = [
    ...hub.geminiKeys.map((k) => ({ id: `gemini:${k.id}`, label: k.hint, provider: "gemini", usage: k.token_usage })),
    ...hub.metaKeys.map((k) => ({ id: `meta:${k.id}`, label: k.hint, provider: "meta", usage: k.token_usage })),
    ...hub.vercelKeys.map((k) => ({ id: `vercel:${k.id}`, label: k.hint, provider: "vercel", usage: k.token_usage })),
    ...hub.compatProviders.map((p) => ({ id: `compat:${p.id}`, label: p.name, provider: p.name, usage: p.token_usage })),
  ];
  const planMetaForAccount = (account: (typeof hub.accounts)[number]): PlanPriceMeta => ({
    provider: account.provider,
    planName: account.plan_name,
    healthDetail: account.health_detail,
  });
  const estimates: ReadonlyArray<CostEstimate> = payPerUse.map((entry) => estimateUsageCost(entry.usage, entry.provider));
  const accountEstimates: ReadonlyArray<CostEstimate> = hub.accounts.map((account) =>
    estimateAccountCost(account.token_usage, account.provider),
  );
  const stencilEstimates: ReadonlyArray<CostEstimate> = hub.stencilKeys.map((entry) =>
    estimateAccountCost(entry.token_usage, "stencil"),
  );
  const fireworksEstimates: ReadonlyArray<CostEstimate> = hub.fireworksKeys.map((entry) =>
    estimateAccountCost(entry.token_usage, "fireworks"),
  );
  const savings = summarizeSavings(
    [
      ...hub.accounts.map((account, i) => ({
        role: "subscription" as const,
        monthlyPriceUsd: account.plan_price_usd,
        estimatedMonthlyPriceUsd: resolvePlanPrice(account.plan_price_usd, planMetaForAccount(account)).monthlyUsd,
        estimate: accountEstimates[i]!,
      })),
      ...hub.stencilKeys.map((entry, i) => ({
        role: "subscription" as const,
        monthlyPriceUsd: entry.plan_price_usd,
        estimatedMonthlyPriceUsd: resolvePlanPrice(entry.plan_price_usd, {
          provider: "stencil",
          planName: entry.plan_name,
          planStatus: entry.plan_status,
          planExempt: entry.plan_exempt,
          healthDetail: entry.health_detail,
        }).monthlyUsd,
        estimate: stencilEstimates[i]!,
      })),
      ...hub.fireworksKeys.map((entry, i) => ({
        role: "subscription" as const,
        monthlyPriceUsd: entry.plan_price_usd,
        estimatedMonthlyPriceUsd: resolvePlanPrice(entry.plan_price_usd, {
          provider: "fireworks",
          planName: entry.plan_name,
          planStatus: entry.plan_status,
          healthDetail: entry.health_detail,
        }).monthlyUsd,
        estimate: fireworksEstimates[i]!,
      })),
      ...payPerUse.map((entry, i) => ({
        role: "api_key" as const,
        estimate: estimates[i]!,
      })),
    ],
    { months },
  );
  const summary = summarizeEstimates([...accountEstimates, ...stencilEstimates, ...fireworksEstimates, ...estimates]);
  const apiEquivalentLabel = summary.status === "unavailable" ? "—" : formatUSD(summary.usd);
  const apiEquivalentSub =
    summary.status === "unavailable"
      ? "models unpriced"
      : summary.partial
        ? summary.unpricedCount > 0
          ? `${summary.pricedCount} priced · ${summary.unpricedCount} unpriced`
          : "partial · legacy tokens unpriced"
        : "list price · not your bill";
  const planNetLabel = savings.planNetSavedUsd === null ? "—" : formatSignedUSD(savings.planNetSavedUsd);
  const planNetSub =
    savings.comparablePlanCount === 0
      ? savings.unconfiguredPlanCount > 0
        ? "set plan fees"
        : "no subscription plans"
      : `${formatUSD(savings.planApiEquivUsd)} API-equiv. − ${formatUSD(savings.comparablePlanCostUsd)} fees`;
  const hasSubscriptionPlans =
    savings.configuredPlanCount + savings.estimatedPlanCount + savings.unconfiguredPlanCount > 0;
  const hasEstimatedPlanFees = savings.estimatedPlanCount > 0;
  const planShare =
    savings.comparablePlanCostUsd > 0 && savings.planApiEquivUsd > 0
      ? Math.min(100, (savings.comparablePlanCostUsd / savings.planApiEquivUsd) * 100)
      : savings.planApiEquivUsd > 0
        ? 0
        : 100;

  return (
    <>
      <PageHeading title="Overview" sub="Every upstream behind one hub" />

      <Panel className="grid grid-cols-2 gap-px bg-line sm:grid-cols-3 lg:grid-cols-5">
        <Metric
          label="Requests"
          value={compact(requests)}
          sub={failures ? `${compact(failures)} failed` : "no failures"}
          className="bg-surface"
        />
        <Metric
          label="Cache hit"
          value={percent(read, read + write + input)}
          sub={`${compact(read)} read · ${compact(write)} write`}
          className="bg-surface"
        />
        <Metric
          label="API-equivalent"
          value={apiEquivalentLabel}
          sub={apiEquivalentSub}
          className="bg-surface"
        />
        <Metric
          label="Plan net savings"
          value={planNetLabel}
          sub={planNetSub}
          className="bg-surface"
        />
        <Metric
          label="Health"
          value={`${healthy}/${hub.accounts.length + hub.stencilKeys.length + hub.fireworksKeys.length}`}
          sub={urgent.length ? `${urgent.length} need sign-in` : limited.length ? `${limited.length} rate-limited` : "all accounts OK"}
          className="bg-surface"
        />
      </Panel>
      <p className="mt-1.5 text-[11px] text-muted">
        Since tracking started · {compact(input)} in / {compact(output)} out · {hub.machines.length} client keys
      </p>

      {hasSubscriptionPlans ? (
        <Panel className="mt-3 p-4">
          <div className="flex flex-wrap items-baseline justify-between gap-2">
            <h2 className="text-[11px] font-semibold uppercase tracking-[0.08em] text-muted">
              Subscription value · {months} {months === 1 ? "month" : "months"}
            </h2>
            <span className="text-[11px] text-muted">API list price vs what you pay</span>
          </div>
          {savings.planNetSavedUsd !== null ? (
            <p className="tnum mt-2 text-[13px]">
              <span className="font-medium text-fg">{formatUSD(savings.planApiEquivUsd)}</span> API-equiv. −{" "}
              <span className="font-medium text-fg">{formatUSD(savings.comparablePlanCostUsd)}</span> plan fees ={" "}
              <span className={`font-semibold ${savings.planNetSavedUsd >= 0 ? "text-ok" : "text-bad"}`}>
                {formatSignedUSD(savings.planNetSavedUsd)}
              </span>
              {savings.planRoiMultiple !== null ? (
                <span className="text-muted"> · {savings.planRoiMultiple.toFixed(1)}× return</span>
              ) : null}
            </p>
          ) : (
            <p className="mt-2 text-[13px] text-muted">
              {savings.unconfiguredPlanCount > 0
                ? "Set each subscription's monthly fee to compute cash savings."
                : "API-equivalent cost is unavailable for the configured plans."}
            </p>
          )}
          <Meter
            value={planShare}
            tone={savings.planNetSavedUsd !== null && savings.planNetSavedUsd < 0 ? "bad" : "ok"}
            label={`Plan fees ${formatUSD(savings.comparablePlanCostUsd)} of API-equivalent ${formatUSD(savings.planApiEquivUsd)}`}
          />
          <p className="tnum mt-1.5 flex flex-wrap items-center gap-x-2 gap-y-0.5 text-[11px] text-muted">
            <span>
              Cache discount <span className="text-ok">{formatUSD(savings.planCacheSavedUsd)}</span> · included in API-equiv.,
              not added to plan savings
            </span>
            {savings.unpricedPlanCount > 0 ? (
              <span title="These plans' models have no list price; their fees are still shown in total fees.">
                {savings.unpricedPlanCount} unpriced
              </span>
            ) : null}
            {hasEstimatedPlanFees ? (
              <span title="Tiers inferred from provider and plan labels; set exact fees on Accounts.">
                includes {savings.estimatedPlanCount} estimated {savings.estimatedPlanCount === 1 ? "fee" : "fees"} (
                {formatUSD(savings.estimatedPlanCostUsd)})
              </span>
            ) : null}
            {savings.unconfiguredPlanCount > 0 ? (
              <Link href={href("subscriptions")} className="font-medium text-accent underline underline-offset-2">
                Set {savings.unconfiguredPlanCount} plan {savings.unconfiguredPlanCount === 1 ? "fee" : "fees"}
              </Link>
            ) : null}
          </p>
        </Panel>
      ) : null}

      {urgent.length > 0 ? (
        <div className="mt-4 rounded-lg border border-bad/50 bg-surface p-3">
          <div className="flex items-center gap-2 text-[13px] font-semibold text-bad">
            <TriangleAlert aria-hidden className="size-4 shrink-0" />
            {urgent.length} {urgent.length === 1 ? "account needs" : "accounts need"} attention
          </div>
          <ul className="mt-2 grid gap-1.5">
            {urgent.map((a) => {
              const provider = PROVIDER_LOGIN[a.provider];
              return (
                <li key={a.id} className="flex flex-wrap items-center justify-between gap-2 text-[13px]">
                  <span className="min-w-0 break-words">
                    <span className="font-medium">{accountTitle(a)}</span>
                    <span className="text-muted"> · {a.health_detail || a.provider}</span>
                  </span>
                  {provider && a.can_refresh !== false ? (
                    <Button variant="primary" onClick={() => start(provider, a.name ?? a.id, accountTitle(a))}>
                      Sign in again
                    </Button>
                  ) : (
                    <Link href={href("subscriptions")} className="font-medium text-accent underline underline-offset-2">
                      Open accounts
                    </Link>
                  )}
                </li>
              );
            })}
          </ul>
        </div>
      ) : null}

      {limited.length > 0 ? (
        <p className="mt-3 text-[12px] text-warn">
          {limited.length} {limited.length === 1 ? "account is" : "accounts are"} rate-limited
          {nextReset ? ` · next reset ${relative(new Date(nextReset).toISOString(), now)}` : ""}
        </p>
      ) : null}

      <div className="mb-2 mt-6 flex items-center justify-between gap-2">
        <h2 className="text-[11px] font-semibold uppercase tracking-[0.08em] text-muted">Accounts</h2>
        <Link href={href("subscriptions")} className="inline-flex items-center gap-0.5 text-[12px] font-medium text-muted hover:text-fg">
          Manage
          <ChevronRight aria-hidden className="size-3.5" />
        </Link>
      </div>
      {hub.accounts.length === 0 && hub.stencilKeys.length === 0 && hub.fireworksKeys.length === 0 ? (
        <Empty title="No accounts connected">
          <Link href={href("subscriptions")} className="font-medium text-accent underline underline-offset-2">
            Connect a plan or API key
          </Link>
        </Empty>
      ) : (
        <Panel>
          <ul className="divide-y divide-line">
            {hub.accounts.map((account) => {
              const health = healthOf(account.health);
              const estimate = estimateAccountCost(account.token_usage, account.provider);
              const resolved = resolvePlanPrice(account.plan_price_usd, planMetaForAccount(account));
              const planValue = computePlanValue(estimate, account.plan_price_usd, months, {
                estimatedMonthlyPriceUsd: resolved.monthlyUsd,
                priceBasis: resolved.basis,
              });
              const hasUsage = (account.token_usage?.requests ?? 0) > 0;
              return (
                <li key={account.id} className="px-4 py-3">
                  <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1">
                    <div className="flex min-w-0 items-center gap-2">
                      <StatusDot tone={health.tone} />
                      <span className="truncate font-medium">{accountTitle(account)}</span>
                      <span className="shrink-0 text-[12px] text-muted">{account.provider}</span>
                    </div>
                    <div className="flex shrink-0 items-center gap-3 text-[11px] text-muted">
                      {health.tone !== "ok" ? <StatusDot tone={health.tone} label={health.label} /> : null}
                      <QuotaAsOf account={account} now={now} />
                    </div>
                  </div>
                  <div className="mt-2 pl-3.5">
                    <AccountQuotaStrip account={account} now={now} />
                  </div>
                  {hasUsage && estimate.status !== "unavailable" ? <PlanValueLine estimate={estimate} planValue={planValue} /> : null}
                </li>
              );
            })}
          </ul>
        </Panel>
      )}

      {hub.fireworksKeys.length > 0 ? (
        <>
          <h2 className="mb-2 mt-6 text-[11px] font-semibold uppercase tracking-[0.08em] text-muted">Fireworks Nexus</h2>
          <Panel>
            <ul className="divide-y divide-line">
              {hub.fireworksKeys.map((entry) => (
                <FireworksSubscription key={entry.id} account={entry} now={now} months={months} />
              ))}
            </ul>
          </Panel>
        </>
      ) : null}

      {hub.stencilKeys.length > 0 ? (
        <>
          <h2 className="mb-2 mt-6 text-[11px] font-semibold uppercase tracking-[0.08em] text-muted">OMP Pass</h2>
          <Panel>
            <ul className="divide-y divide-line">
              {hub.stencilKeys.map((entry) => (
                <StencilSubscription key={entry.id} account={entry} now={now} months={months} />
              ))}
            </ul>
          </Panel>
        </>
      ) : null}

      {payPerUse.length > 0 ? (
        <>
          <h2 className="mb-2 mt-6 text-[11px] font-semibold uppercase tracking-[0.08em] text-muted">API keys</h2>
          <Panel>
            <table className="w-full border-collapse text-[13px]">
              <caption className="sr-only">API-key credentials with estimated spend</caption>
              <tbody className="divide-y divide-line">
                {payPerUse.map((entry, i) => {
                  const u = entry.usage ?? {};
                  return (
                    <tr key={entry.id}>
                      <th scope="row" className="px-4 py-2.5 text-left font-normal">
                        <div className="break-all font-medium sm:max-w-md sm:truncate">{entry.label}</div>
                        <div className="text-[11px] text-muted">
                          {entry.provider} · {compact(u.requests)} req
                          {u.failures ? ` (${compact(u.failures)} failed)` : ""}
                        </div>
                      </th>
                      <td className="hidden px-3 py-2.5 text-right text-[12px] text-muted sm:table-cell">
                        {u.last_request_at ? `last ${relative(u.last_request_at, now)}` : "never"}
                      </td>
                      <td className="tnum whitespace-nowrap px-4 py-2.5 text-right font-medium">
                        <div>{formatEstimate(estimates[i]!)}</div>
                        {(estimates[i]!.cacheSaved ?? 0) > 0 ? (
                          <div className="text-[11px] font-normal text-ok">cache saved {formatCacheSaved(estimates[i]!)}</div>
                        ) : null}
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </Panel>
          <p className="mt-1.5 text-[11px] text-muted">Estimated from list prices; provider billing is authoritative.</p>
        </>
      ) : null}
    </>
  );
}
