"use client";

import { LogIn, RotateCcw, Trash2 } from "lucide-react";
import { useState, type FormEvent } from "react";
import * as Result from "effect/Result";
import { errorMessage, run } from "@/lib/api/client";
import { addFireworksKey, removeFireworksKey } from "@/lib/api/fireworks";
import { addGeminiKey, removeGeminiKey } from "@/lib/api/gemini";
import { addMetaKey, removeMetaKey } from "@/lib/api/meta";
import { addVercelKey, removeVercelKey } from "@/lib/api/vercel";
import { resetCooldown, type Account, type CompatProvider, type FireworksKey, type GeminiKey, type MetaKey, type VercelKey } from "@/lib/api/hub";
import { useNow } from "@/lib/hooks/useResource";
import { useHub, useHubData } from "@/lib/hub-context";
import { accountTitle, healthOf, needsSignIn, PROVIDER_LOGIN, PROVIDERS } from "@/lib/domain";
import { local, relative } from "@/lib/format";
import { useFlow } from "../flow";
import { QuotaAsOf, QuotaWindowView } from "../quota";
import { UsageStats } from "../usage-stats";
import { Button, Card, ErrorNote, Input, PageHeading, Pill, SectionTitle, toneText } from "../ui";

function GeminiRow({ entry, onError }: { readonly entry: GeminiKey; readonly onError: (message: string) => void }) {
  const { hub } = useHub();
  const [busy, setBusy] = useState(false);
  const remove = async () => {
    if (!window.confirm(`Remove Gemini key ${entry.hint}? Gemini requests stop using it immediately.`)) return;
    setBusy(true);
    const result = await run(removeGeminiKey(entry.id));
    setBusy(false);
    if (Result.isSuccess(result)) {
      onError("");
      hub.refresh();
    } else onError(`Remove failed: ${errorMessage(result.failure)}`);
  };
  return (
    <Card>
      <div className="flex items-start justify-between gap-2">
        <div className="min-w-0">
          <div className="break-all font-semibold">{entry.hint}</div>
          <div className="break-all text-xs text-muted">API key · {entry.base_url || "Google AI Studio"}</div>
        </div>
        <Pill tone="info">Pay per token</Pill>
      </div>
      <p className="mt-2 text-sm text-muted">No limits: billed per token.</p>
      <div className="mt-3">
        <UsageStats usage={entry.token_usage} />
      </div>
      <div className="mt-3">
        <Button variant="danger" busy={busy} onClick={() => void remove()}>
          <Trash2 aria-hidden className="size-4" />
          Remove
        </Button>
      </div>
    </Card>
  );
}

function MetaRow({ entry, onError }: { readonly entry: MetaKey; readonly onError: (message: string) => void }) {
  const { hub } = useHub();
  const [busy, setBusy] = useState(false);
  const remove = async () => {
    if (!window.confirm(`Remove Meta key ${entry.hint}? Meta Muse requests stop using it immediately.`)) return;
    setBusy(true);
    const result = await run(removeMetaKey(entry.id));
    setBusy(false);
    if (Result.isSuccess(result)) {
      onError("");
      hub.refresh();
    } else onError(`Remove failed: ${errorMessage(result.failure)}`);
  };
  return (
    <Card>
      <div className="flex items-start justify-between gap-2">
        <div className="min-w-0">
          <div className="break-all font-semibold">{entry.hint}</div>
          <div className="break-all text-xs text-muted">API key · {entry.base_url || "https://api.meta.ai/v1"}</div>
        </div>
        <Pill tone="info">Pay per token</Pill>
      </div>
      <p className="mt-2 text-sm text-muted">Meta Muse models (muse-spark-1.3, muse-wonder-1.0, muse-ember-1.0).</p>
      <div className="mt-3">
        <UsageStats usage={entry.token_usage} />
      </div>
      <div className="mt-3">
        <Button variant="danger" busy={busy} onClick={() => void remove()}>
          <Trash2 aria-hidden className="size-4" />
          Remove
        </Button>
      </div>
    </Card>
  );
}

function VercelRow({ entry, onError }: { readonly entry: VercelKey; readonly onError: (message: string) => void }) {
  const { hub } = useHub();
  const [busy, setBusy] = useState(false);
  const remove = async () => {
    if (!window.confirm(`Remove Vercel AI Gateway key ${entry.hint}? vercel/* requests stop using it immediately.`)) return;
    setBusy(true);
    const result = await run(removeVercelKey(entry.id));
    setBusy(false);
    if (Result.isSuccess(result)) {
      onError("");
      hub.refresh();
    } else onError(`Remove failed: ${errorMessage(result.failure)}`);
  };
  return (
    <Card>
      <div className="flex items-start justify-between gap-2">
        <div className="min-w-0">
          <div className="break-all font-semibold">{entry.hint}</div>
          <div className="break-all text-xs text-muted">API key · {entry.base_url || "https://ai-gateway.vercel.sh/v1"}</div>
        </div>
        <Pill tone="info">Pay per token</Pill>
      </div>
      <p className="mt-2 text-sm text-muted">
        Vercel AI Gateway models exposed under <code className="font-mono">vercel/&lt;provider&gt;/&lt;model&gt;</code> (auto-discovered from <code className="font-mono">/v1/models</code>).
      </p>
      <div className="mt-3">
        <UsageStats usage={entry.token_usage} />
      </div>
      <div className="mt-3">
        <Button variant="danger" busy={busy} onClick={() => void remove()}>
          <Trash2 aria-hidden className="size-4" />
          Remove
        </Button>
      </div>
    </Card>
  );
}

function FireworksRow({ entry, onError }: { readonly entry: FireworksKey; readonly onError: (message: string) => void }) {
  const { hub } = useHub();
  const [busy, setBusy] = useState(false);
  const remove = async () => {
    if (!window.confirm(`Remove Fireworks AI key ${entry.hint}? fireworks/* requests stop using it immediately.`)) return;
    setBusy(true);
    const result = await run(removeFireworksKey(entry.id));
    setBusy(false);
    if (Result.isSuccess(result)) {
      onError("");
      hub.refresh();
    } else onError(`Remove failed: ${errorMessage(result.failure)}`);
  };
  return (
    <Card>
      <div className="flex items-start justify-between gap-2">
        <div className="min-w-0">
          <div className="break-all font-semibold">{entry.hint}</div>
          <div className="break-all text-xs text-muted">API key · {entry.base_url || "https://api.fireworks.ai/inference/v1"}</div>
        </div>
        <Pill tone="info">Pay per token</Pill>
      </div>
      <p className="mt-2 text-sm text-muted">
        Fireworks AI models exposed under <code className="font-mono">fireworks/&lt;model&gt;</code> (auto-discovered from <code className="font-mono">/inference/v1/models</code>).
      </p>
      <div className="mt-3">
        <UsageStats usage={entry.token_usage} />
      </div>
      <div className="mt-3">
        <Button variant="danger" busy={busy} onClick={() => void remove()}>
          <Trash2 aria-hidden className="size-4" />
          Remove
        </Button>
      </div>
    </Card>
  );
}

function CompatProviderRow({ entry }: { readonly entry: CompatProvider }) {
  const keys = entry.keys ?? 0;
  return (
    <Card>
      <div className="flex items-start justify-between gap-2">
        <div className="min-w-0">
          <div className="break-words font-semibold">{entry.name}</div>
          <div className="break-all text-xs text-muted">
            {keys} {keys === 1 ? "key" : "keys"} · {entry.base_url || "OpenAI-compatible provider"}
          </div>
        </div>
        <Pill tone="info">Pay per token</Pill>
      </div>
      <div className="mt-3">
        <UsageStats usage={entry.token_usage} />
      </div>
    </Card>
  );
}

function AccountCard({ account, now }: { readonly account: Account; readonly now: number }) {
  const { start } = useFlow();
  const { hub } = useHub();
  const [resetting, setResetting] = useState(false);
  const [resetError, setResetError] = useState("");
  const health = healthOf(account.health);
  const windows = account.quota_windows ?? [];
  const loginProvider = PROVIDER_LOGIN[account.provider];
  const urgent = needsSignIn(account);
  const cooling = Boolean(account.next_retry_after) || account.health === "limited";
  const extra: Array<readonly [string, string]> = [];
  if (account.access_token_expires_at) extra.push(["Token expires", `${relative(account.access_token_expires_at, now)} · ${local(account.access_token_expires_at)}`]);
  extra.push(["Auto-refresh", account.can_refresh ? (account.last_refresh ? `last ${relative(account.last_refresh, now)}` : "on") : "off (fixed token)"]);
  if (account.next_retry_after) extra.push(["Cooling until", `${relative(account.next_retry_after, now)} · ${local(account.next_retry_after)}`]);

  // After the account's usage was reset upstream (claude.ai, ChatGPT), the hub would otherwise keep
  // skipping it until its recorded retry time.
  const reset = async () => {
    if (!account.auth_index) return;
    setResetting(true);
    setResetError("");
    const result = await run(resetCooldown(account.auth_index));
    setResetting(false);
    if (Result.isFailure(result)) setResetError(errorMessage(result.failure));
    else hub.refresh();
  };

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
      {windows.length > 0 ? <div className="mt-2"><QuotaAsOf account={account} now={now} /></div> : null}
      <div className="mt-3 flex flex-wrap gap-2">
        {loginProvider && account.can_refresh !== false ? (
          <Button variant={urgent ? "primary" : "secondary"} onClick={() => start(loginProvider, account.name ?? account.id, accountTitle(account))}>
            <LogIn aria-hidden className="size-4" />
            Sign in again
          </Button>
        ) : null}
        {cooling && account.auth_index ? (
          <Button variant="secondary" busy={resetting} onClick={() => void reset()} title="Use after the account's usage was reset: the hub stops waiting for its retry time">
            <RotateCcw aria-hidden className="size-4" />
            Usage was reset
          </Button>
        ) : null}
      </div>
      {resetError ? <ErrorNote>{resetError}</ErrorNote> : null}
      {!(loginProvider && account.can_refresh !== false) && urgent ? (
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
  const { hub: resource } = useHub();
  const { start } = useFlow();
  const now = useNow(15_000);
  const [addingKind, setAddingKind] = useState<"gemini" | "meta" | "vercel" | "fireworks" | null>(null);
  const [key, setKey] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  const toggleAdding = (kind: "gemini" | "meta" | "vercel" | "fireworks") => {
    setAddingKind((prev) => (prev === kind ? null : kind));
    setKey("");
    setError("");
  };

  const add = async (event: FormEvent) => {
    event.preventDefault();
    if (!addingKind) return;
    setBusy(true);
    const effect =
      addingKind === "meta"
        ? addMetaKey(key.trim())
        : addingKind === "vercel"
          ? addVercelKey(key.trim())
          : addingKind === "fireworks"
            ? addFireworksKey(key.trim())
            : addGeminiKey(key.trim());
    const result = await run(effect);
    setBusy(false);
    if (Result.isSuccess(result)) {
      setKey("");
      setError("");
      setAddingKind(null);
      resource.refresh();
    } else {
      const label = addingKind === "meta" ? "Meta" : addingKind === "vercel" ? "Vercel" : addingKind === "fireworks" ? "Fireworks" : "Gemini";
      setError(`Could not add the ${label} key: ${errorMessage(result.failure)}`);
    }
  };

  const byProvider = new Map<string, Account[]>();
  for (const account of hub.accounts) {
    if (account.provider === "agy-host") continue; // shown in the google · agy group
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
          <Button variant={addingKind === "gemini" ? "primary" : "secondary"} aria-expanded={addingKind === "gemini"} onClick={() => toggleAdding("gemini")}>
            Gemini API key (pay per token)
          </Button>
          <Button variant={addingKind === "meta" ? "primary" : "secondary"} aria-expanded={addingKind === "meta"} onClick={() => toggleAdding("meta")}>
            Meta API key (Muse)
          </Button>
          <Button variant={addingKind === "vercel" ? "primary" : "secondary"} aria-expanded={addingKind === "vercel"} onClick={() => toggleAdding("vercel")}>
            Vercel AI Gateway key
          </Button>
          <Button variant={addingKind === "fireworks" ? "primary" : "secondary"} aria-expanded={addingKind === "fireworks"} onClick={() => toggleAdding("fireworks")}>
            Fireworks AI key
          </Button>
        </div>
        <p className="mt-2 text-xs text-muted">
          Google Antigravity signs your Google AI plan in through agy, which keeps the login; its Gemini models then appear for every API key. Gemini, Meta, Vercel AI Gateway, and Fireworks AI keys are billed per token instead.
        </p>
        {addingKind === "gemini" ? (
          <form onSubmit={(e) => void add(e)} className="mt-4 border-t border-line pt-4">
            <p className="text-sm text-muted">
              A Gemini API key from{" "}
              <a className="underline" href="https://aistudio.google.com/apikey" target="_blank" rel="noopener noreferrer">
                Google AI Studio
              </a>
              , billed per token. Use a project with billing on: Google may train on free-tier prompts.
            </p>
            <div className="mt-3 flex flex-col gap-2 sm:flex-row">
              <Input id="gemini-key" label="Gemini API key" type="password" placeholder="Gemini API key" autoComplete="off" autoCapitalize="none" spellCheck={false} required value={key} onChange={(e) => setKey(e.target.value)} />
              <Button type="submit" variant="primary" busy={busy}>
                Add
              </Button>
            </div>
          </form>
        ) : null}
        {addingKind === "meta" ? (
          <form onSubmit={(e) => void add(e)} className="mt-4 border-t border-line pt-4">
            <p className="text-sm text-muted">
              A Meta Model API key from{" "}
              <a className="underline" href="https://dev.meta.ai/api-keys" target="_blank" rel="noopener noreferrer">
                dev.meta.ai/api-keys
              </a>
              , billed per token. Exposes Meta Muse models (<code className="font-mono">muse-spark-1.3</code>, <code className="font-mono">muse-wonder-1.0</code>, <code className="font-mono">muse-ember-1.0</code>, etc.) via <code className="font-mono">https://api.meta.ai/v1</code>.
            </p>
            <div className="mt-3 flex flex-col gap-2 sm:flex-row">
              <Input id="meta-key" label="Meta API key" type="password" placeholder="Meta Model API key" autoComplete="off" autoCapitalize="none" spellCheck={false} required value={key} onChange={(e) => setKey(e.target.value)} />
              <Button type="submit" variant="primary" busy={busy}>
                Add
              </Button>
            </div>
          </form>
        ) : null}
        {addingKind === "vercel" ? (
          <form onSubmit={(e) => void add(e)} className="mt-4 border-t border-line pt-4">
            <p className="text-sm text-muted">
              A Vercel AI Gateway key from{" "}
              <a className="underline" href="https://vercel.com/dashboard" target="_blank" rel="noopener noreferrer">
                Vercel AI Gateway
              </a>
              , billed per token. Auto-discovers language models from <code className="font-mono">https://ai-gateway.vercel.sh/v1</code> and exposes them under <code className="font-mono">vercel/&lt;provider&gt;/&lt;model&gt;</code> (for example <code className="font-mono">vercel/anthropic/claude-opus-5.5</code>, <code className="font-mono">vercel/openai/gpt-6.1-sol</code>).
            </p>
            <div className="mt-3 flex flex-col gap-2 sm:flex-row">
              <Input id="vercel-key" label="Vercel AI Gateway key" type="password" placeholder="Vercel AI Gateway API key (vck_...)" autoComplete="off" autoCapitalize="none" spellCheck={false} required value={key} onChange={(e) => setKey(e.target.value)} />
              <Button type="submit" variant="primary" busy={busy}>
                Add
              </Button>
            </div>
          </form>
        ) : null}
        {addingKind === "fireworks" ? (
          <form onSubmit={(e) => void add(e)} className="mt-4 border-t border-line pt-4">
            <p className="text-sm text-muted">
              A Fireworks AI API key from{" "}
              <a className="underline" href="https://app.fireworks.ai/settings/users/api-keys" target="_blank" rel="noopener noreferrer">
                Fireworks AI
              </a>
              , billed per token. Auto-discovers models from <code className="font-mono">https://api.fireworks.ai/inference/v1</code> and exposes them under <code className="font-mono">fireworks/&lt;model&gt;</code> (for example <code className="font-mono">fireworks/deepseek-v4p1-flash-1214-ultrafast</code>, <code className="font-mono">fireworks/glm-5p3-fast</code>).
            </p>
            <div className="mt-3 flex flex-col gap-2 sm:flex-row">
              <Input id="fireworks-key" label="Fireworks AI key" type="password" placeholder="Fireworks AI API key (fw_...)" autoComplete="off" autoCapitalize="none" spellCheck={false} required value={key} onChange={(e) => setKey(e.target.value)} />
              <Button type="submit" variant="primary" busy={busy}>
                Add
              </Button>
            </div>
          </form>
        ) : null}
        {error ? (
          <div className="mt-2">
            <ErrorNote>{error}</ErrorNote>
          </div>
        ) : null}
      </Card>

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
      {hub.geminiKeys.length > 0 ? (
        <section>
          <SectionTitle>
            gemini · {hub.geminiKeys.length} {hub.geminiKeys.length === 1 ? "key" : "keys"}
          </SectionTitle>
          <div className="grid gap-3 xl:grid-cols-2">
            {hub.geminiKeys.map((entry) => (
              <GeminiRow key={entry.id} entry={entry} onError={setError} />
            ))}
          </div>
        </section>
      ) : null}
      {hub.metaKeys.length > 0 ? (
        <section>
          <SectionTitle>
            meta · {hub.metaKeys.length} {hub.metaKeys.length === 1 ? "key" : "keys"}
          </SectionTitle>
          <div className="grid gap-3 xl:grid-cols-2">
            {hub.metaKeys.map((entry) => (
              <MetaRow key={entry.id} entry={entry} onError={setError} />
            ))}
          </div>
        </section>
      ) : null}
      {hub.vercelKeys.length > 0 ? (
        <section>
          <SectionTitle>
            vercel · {hub.vercelKeys.length} {hub.vercelKeys.length === 1 ? "key" : "keys"}
          </SectionTitle>
          <div className="grid gap-3 xl:grid-cols-2">
            {hub.vercelKeys.map((entry) => (
              <VercelRow key={entry.id} entry={entry} onError={setError} />
            ))}
          </div>
        </section>
      ) : null}
      {hub.fireworksKeys.length > 0 ? (
        <section>
          <SectionTitle>
            fireworks · {hub.fireworksKeys.length} {hub.fireworksKeys.length === 1 ? "key" : "keys"}
          </SectionTitle>
          <div className="grid gap-3 xl:grid-cols-2">
            {hub.fireworksKeys.map((entry) => (
              <FireworksRow key={entry.id} entry={entry} onError={setError} />
            ))}
          </div>
        </section>
      ) : null}
      {hub.compatProviders.length > 0 ? (
        <section>
          <SectionTitle>
            openai-compatible · {hub.compatProviders.length} {hub.compatProviders.length === 1 ? "provider" : "providers"}
          </SectionTitle>
          <div className="grid gap-3 xl:grid-cols-2">
            {hub.compatProviders.map((entry) => (
              <CompatProviderRow key={entry.id} entry={entry} />
            ))}
          </div>
        </section>
      ) : null}
    </>
  );
}
