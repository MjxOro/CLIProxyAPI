"use client";

import { LogIn } from "lucide-react";
import type { Account } from "@/lib/api/hub";
import { useNow } from "@/lib/hooks/useResource";
import { useHubData } from "@/lib/hub-context";
import { accountTitle, healthOf, needsSignIn, PROVIDER_LOGIN, PROVIDERS } from "@/lib/domain";
import { local, relative } from "@/lib/format";
import { useFlow } from "../flow";
import { QuotaWindowView } from "../quota";
import { UsageStats } from "../usage-stats";
import { Button, Card, Empty, PageHeading, Pill, SectionTitle, toneText } from "../ui";

function AccountCard({ account, now }: { readonly account: Account; readonly now: number }) {
  const { start } = useFlow();
  const health = healthOf(account.health);
  const windows = account.quota_windows ?? [];
  const loginProvider = PROVIDER_LOGIN[account.provider];
  const urgent = needsSignIn(account);
  const extra: Array<readonly [string, string]> = [];
  if (account.access_token_expires_at) extra.push(["Token expires", `${relative(account.access_token_expires_at, now)} · ${local(account.access_token_expires_at)}`]);
  extra.push(["Auto-refresh", account.can_refresh ? (account.last_refresh ? `last ${relative(account.last_refresh, now)}` : "on") : "off (fixed token)"]);
  if (account.next_retry_after) extra.push(["Cooling until", `${relative(account.next_retry_after, now)} · ${local(account.next_retry_after)}`]);

  return (
    <Card alert={account.health === "sign_in"}>
      <div className="flex items-start justify-between gap-2">
        <div className="min-w-0">
          <div className="break-words font-semibold">{accountTitle(account)}</div>
          <div className="break-all text-xs text-muted">
            {account.provider} · {account.name ?? account.id}
          </div>
        </div>
        <Pill tone={health.tone}>{health.label}</Pill>
      </div>
      {account.health_detail ? <p className={`mt-1 text-sm ${toneText(health.tone)}`}>{account.health_detail}</p> : null}
      {windows.length > 0 ? (
        <div className="mt-3 grid gap-3 sm:grid-cols-2">
          {windows.map((w) => (
            <QuotaWindowView key={w.name} win={w} now={now} />
          ))}
        </div>
      ) : ["claude", "codex"].includes(account.provider) ? (
        <p className="mt-2 text-sm text-muted">Limits appear after this account serves a request.</p>
      ) : null}
      <div className="mt-3">
        <UsageStats usage={account.token_usage} extra={extra} />
      </div>
      {loginProvider && account.can_refresh !== false ? (
        <div className="mt-3">
          <Button variant={urgent ? "primary" : "secondary"} onClick={() => start(loginProvider, account.name ?? account.id, accountTitle(account))}>
            <LogIn aria-hidden className="size-4" />
            Sign in again
          </Button>
        </div>
      ) : urgent ? (
        <p className="mt-3 text-sm text-muted">
          Fixed token: replace it with a new one (for Claude, <code className="font-mono">claude setup-token</code> and{" "}
          <code className="font-mono">-claude-setup-token</code> on the hub), or remove it and add the subscription above.
        </p>
      ) : null}
    </Card>
  );
}

export function SubscriptionsView() {
  const hub = useHubData();
  const { start } = useFlow();
  const now = useNow(15_000);

  const byProvider = new Map<string, Account[]>();
  for (const account of hub.accounts) {
    const list = byProvider.get(account.provider);
    if (list) list.push(account);
    else byProvider.set(account.provider, [account]);
  }

  return (
    <>
      <PageHeading title="Subscriptions" />
      <Card>
        <h2 className="font-semibold">Add a subscription</h2>
        <p className="mt-1 text-sm text-muted">Sign in to the provider; the hub keeps the login refreshed from then on.</p>
        <div className="mt-3 flex flex-wrap gap-2">
          {PROVIDERS.map((p) => (
            <Button key={p.id} onClick={() => start(p.id)}>
              {p.label}
            </Button>
          ))}
        </div>
      </Card>

      {hub.accounts.length === 0 ? (
        <div className="mt-4">
          <Empty title="No subscriptions yet">Add one above.</Empty>
        </div>
      ) : null}
      {[...byProvider].map(([provider, list]) => (
        <section key={provider}>
          <SectionTitle>
            {provider} · {list.length} {list.length === 1 ? "account" : "accounts"}
          </SectionTitle>
          <div className="grid gap-3 xl:grid-cols-2">
            {list.map((a) => (
              <AccountCard key={a.id} account={a} now={now} />
            ))}
          </div>
        </section>
      ))}
    </>
  );
}
