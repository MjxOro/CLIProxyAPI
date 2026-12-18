"use client";

import { TriangleAlert } from "lucide-react";
import type { Usage } from "@/lib/api/hub";
import { useNow } from "@/lib/hooks/useResource";
import { useHubData } from "@/lib/hub-context";
import { accountTitle, needsSignIn, PROVIDER_LOGIN } from "@/lib/domain";
import { compact, percent } from "@/lib/format";
import { useFlow } from "../flow";
import { QuotaMatrix } from "../quota";
import { Button, Card, Empty, PageHeading, SectionTitle } from "../ui";

function Tile({ label, value, sub }: { readonly label: string; readonly value: string; readonly sub?: string }) {
  return (
    <Card className="p-3">
      <div className="text-xs text-muted">{label}</div>
      <div className="mt-0.5 text-xl font-semibold tabular-nums sm:text-2xl">{value}</div>
      {sub ? <div className="text-xs text-muted">{sub}</div> : null}
    </Card>
  );
}

export function OverviewView() {
  const hub = useHubData();
  const { start } = useFlow();
  const now = useNow(15_000);
  const urgent = hub.accounts.filter(needsSignIn);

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
  const healthy = hub.accounts.filter((a) => a.health === "ok").length;
  const subscriptionCount =
    hub.accounts.length +
    hub.geminiKeys.length +
    hub.metaKeys.length +
    hub.vercelKeys.length +
    hub.fireworksKeys.length +
    hub.compatProviders.length;

  return (
    <>
      <PageHeading title="Overview" />
      {urgent.length > 0 ? (
        <Card alert className="mb-4">
          <div className="flex items-center gap-2 font-semibold text-bad">
            <TriangleAlert aria-hidden className="size-5 shrink-0" />
            {urgent.length} {urgent.length === 1 ? "subscription needs" : "subscriptions need"} a new sign-in
          </div>
          <ul className="mt-2 grid gap-2">
            {urgent.map((a) => {
              const provider = PROVIDER_LOGIN[a.provider];
              return (
                <li key={a.id} className="flex flex-wrap items-center justify-between gap-2">
                  <span className="min-w-0 break-words text-sm">
                    <span className="font-medium">{accountTitle(a)}</span> <span className="text-muted">({a.provider})</span>
                  </span>
                  {provider && a.can_refresh !== false ? (
                    <Button variant="primary" onClick={() => start(provider, a.name ?? a.id, accountTitle(a))}>
                      Sign in again
                    </Button>
                  ) : (
                    <a href="#subscriptions" className="inline-flex min-h-11 items-center text-sm font-semibold underline">
                      See how
                    </a>
                  )}
                </li>
              );
            })}
          </ul>
        </Card>
      ) : null}

      <div className="grid grid-cols-2 gap-3 lg:grid-cols-4">
        <Tile label="Subscriptions" value={String(subscriptionCount)} sub={`${healthy} healthy`} />
        <Tile label="Requests" value={compact(requests)} sub={failures ? `${compact(failures)} failed` : "no failures"} />
        <Tile label="Input / output tokens" value={`${compact(input)} / ${compact(output)}`} />
        <Tile label="Cache read / write" value={`${compact(read)} / ${compact(write)}`} sub={`${percent(read, read + write + input)} hit`} />
      </div>
      <p className="mt-1 text-xs text-muted">Totals since tracking started. API keys: {hub.machines.length}.</p>

      <SectionTitle>Quota</SectionTitle>
      {subscriptionCount === 0 ? (
        <Empty title="No subscriptions yet">Add one under Subscriptions.</Empty>
      ) : (
        <QuotaMatrix
          accounts={hub.accounts}
          geminiKeys={hub.geminiKeys}
          metaKeys={hub.metaKeys}
          vercelKeys={hub.vercelKeys}
          fireworksKeys={hub.fireworksKeys}
          compatProviders={hub.compatProviders}
          now={now}
        />
      )}
    </>
  );
}
