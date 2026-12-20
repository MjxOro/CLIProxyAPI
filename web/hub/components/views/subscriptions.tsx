"use client";

import { ChevronDown, LogIn, Plus, RotateCcw, Trash2, X } from "lucide-react";
import { useMutation } from "@tanstack/react-query";
import { useEffect, useState, type FormEvent, type ReactNode } from "react";
import { errorMessage, run } from "@/lib/api/client";
import { approveDevice, denyDevice, lookupDevice, type DeviceLoginLookup } from "@/lib/api/device";
import * as Result from "effect/Result";
import type { ApiError } from "@/lib/api/errors";
import { addFireworksKey, removeFireworksKey } from "@/lib/api/fireworks";
import { addGeminiKey, removeGeminiKey } from "@/lib/api/gemini";
import { addMetaKey, removeMetaKey } from "@/lib/api/meta";
import { addStencilKey, removeStencilKey } from "@/lib/api/stencil";
import { addVercelKey, removeVercelKey } from "@/lib/api/vercel";
import { resetCooldown, setPlanPrice, type Account, type CompatProvider, type FireworksKey, type GeminiKey, type MetaKey, type StencilKey, type VercelKey } from "@/lib/api/hub";
import { useNow } from "@/lib/hooks/useNow";
import { apiQueryFn } from "@/lib/query";
import { useHub, useHubData } from "@/lib/hub-context";
import { accountTitle, healthOf, needsSignIn, providerLabel, PROVIDER_LOGIN, PROVIDERS } from "@/lib/domain";
import { local, relative } from "@/lib/format";
import { useFlow } from "../flow";
import { AgyCard } from "../agy";
import { QuotaAsOf } from "../quota";
import { AccountQuotaStrip } from "../quota";
import { CostEstimate } from "../pay-per-use";
import {
  billingMonthsElapsed,
  computePlanValue,
  estimateAccountCost,
  formatCacheSaved,
  formatEstimate,
  formatSignedUSD,
  PLAN_PRICE_PRESETS,
  resolvePlanPrice,
  type CostEstimate as CostEstimateValue,
  type PlanPriceMeta,
  type PlanValue,
} from "@/lib/pricing";
import { ProviderLinks } from "../provider-links";
import { Button, Card, Empty, ErrorNote, Input, PageHeading, Panel, StatusDot } from "../ui";

type KeyKind = "gemini" | "meta" | "vercel" | "fireworks";

const FIREWORKS_REGION_BASE_URL = {
  global: "https://api.fireworks.ai/inference/v1",
  us: "https://us.api.fireworks.ai/inference/v1",
} as const;

type FireworksRegion = keyof typeof FIREWORKS_REGION_BASE_URL;

const KEY_KINDS: Readonly<Record<KeyKind, { readonly label: string; readonly id: string; readonly placeholder: string; readonly docs: string; readonly note: ReactNode }>> = {
  gemini: {
    label: "Gemini API key",
    id: "gemini-key",
    placeholder: "Gemini API key",
    docs: "https://aistudio.google.com/apikey",
    note: <>From Google AI Studio, billed per token. Use a billing-enabled project: Google may train on free-tier prompts.</>,
  },
  meta: {
    label: "Meta API key",
    id: "meta-key",
    placeholder: "Meta Model API key",
    docs: "https://dev.meta.ai/api-keys",
    note: <>From dev.meta.ai, billed per token. Exposes Meta Muse models.</>,
  },
  vercel: {
    label: "Vercel AI Gateway key",
    id: "vercel-key",
    placeholder: "vck_…",
    docs: "https://vercel.com/dashboard",
    note: <>Auto-discovers models and exposes them as <code className="tnum">vercel/&lt;provider&gt;/&lt;model&gt;</code>.</>,
  },
  fireworks: {
    label: "Fireworks Nexus key",
    id: "fireworks-key",
    placeholder: "fw_…",
    docs: "https://nexus.fireworks.ai/settings/api-keys",
    note: (
      <>
        Monthly Nexus plans at nexus.fireworks.ai; keys are separate from app.fireworks.ai. Pro and Team plans
        include Nexus Auto (<code className="tnum">auto</code>) only, while Enterprise adds direct open models
        such as DeepSeek V4.1 Flash 1214 ultrafast. US residency keys use{" "}
        <code className="tnum">us.api.fireworks.ai</code>. Model discovery uses{" "}
        <code className="tnum">GET https://api.fireworks.ai/v1/serverless/models?use_cases=coding</code>{" "}
        and exposes models as <code className="tnum">fireworks/&lt;model&gt;</code>.
      </>
    ),
  },
};

/** Inline editor for a subscription's monthly fee and its API-equivalent value equation. */
function PlanFeeControl({
  accountId,
  priceUsd,
  estimate,
  months,
  planMeta,
  onError,
}: {
  readonly accountId: string;
  readonly priceUsd: number | null | undefined;
  readonly estimate: CostEstimateValue;
  readonly months: number;
  readonly planMeta: PlanPriceMeta;
  readonly onError: (message: string) => void;
}) {
  const { hub } = useHub();
  const [editing, setEditing] = useState(false);
  const [custom, setCustom] = useState(priceUsd != null ? String(priceUsd) : "");
  const resolved = resolvePlanPrice(priceUsd, planMeta);
  const value = computePlanValue(estimate, priceUsd, months, {
    estimatedMonthlyPriceUsd: resolved.monthlyUsd,
    priceBasis: resolved.basis,
  });
  const saveMutation = useMutation<unknown, ApiError, number | null>({
    mutationFn: (monthly) => apiQueryFn(setPlanPrice(accountId, monthly)),
    onSuccess: () => {
      onError("");
      setEditing(false);
      hub.refresh();
    },
    onError: (failure) => onError(`Plan fee failed: ${errorMessage(failure)}`),
  });
  const busy = saveMutation.isPending;
  const save = (monthly: number | null) => saveMutation.mutate(monthly);
  const saveCustom = (event: FormEvent) => {
    event.preventDefault();
    const parsed = Number(custom);
    if (!Number.isFinite(parsed) || parsed < 0) {
      onError("Enter a monthly fee of 0 or more.");
      return;
    }
    save(parsed);
  };

  return (
    <div className="tnum mt-1.5 flex flex-wrap items-center gap-x-2 gap-y-1 pl-3.5 text-[11px] text-muted">
      {value.status === "ok" && value.netSavedUsd !== null ? (
        <span>
          API-equiv. <span className="font-medium text-fg">{formatEstimate(estimate)}</span> −{" "}
          {value.priceSource === "estimated" ? "est. " : ""}plan{" "}
          <span className="font-medium text-fg">
            {value.monthlyPriceUsd != null ? `$${value.monthlyPriceUsd}×${months}` : ""}
          </span>{" "}
          ={" "}
          <span className={`font-medium ${value.netSavedUsd >= 0 ? "text-ok" : "text-bad"}`}>
            {formatSignedUSD(value.netSavedUsd)}
          </span>
          {value.priceSource === "estimated" && value.priceBasis ? (
            <span className="text-muted" title="Rough monthly fee inferred from the provider and plan label; set the real fee to override.">
              {" "}
              · {value.priceBasis}
            </span>
          ) : null}
        </span>
      ) : (
        <span>
          API-equiv. <span className="font-medium text-fg">{formatEstimate(estimate)}</span>
          {value.status === "unavailable" && value.monthlyPriceUsd != null ? (
            <span>
              {" "}
              · est. plan ${value.monthlyPriceUsd}×{months}
            </span>
          ) : null}
        </span>
      )}
      {(estimate.cacheSaved ?? 0) > 0 ? <span className="text-ok">cache saved {formatCacheSaved(estimate)}</span> : null}
      {editing ? (
        <form onSubmit={saveCustom} className="flex flex-wrap items-center gap-1">
          {PLAN_PRICE_PRESETS.map((preset) => (
            <button
              key={preset}
              type="button"
              disabled={busy}
              onClick={() => save(preset)}
              className="min-h-7 rounded border border-line-strong bg-surface px-2 text-[11px] text-fg hover:bg-surface-2"
            >
              ${preset}/mo
            </button>
          ))}
          <input
            aria-label="Custom monthly USD"
            type="number"
            min={0}
            step="0.01"
            value={custom}
            onChange={(e) => setCustom(e.target.value)}
            placeholder="Custom"
            className="h-7 w-20 rounded border border-line-strong bg-surface px-1.5 text-[11px] text-fg"
          />
          <button type="submit" disabled={busy} className="min-h-7 rounded border border-line-strong bg-surface px-2 text-[11px] text-fg hover:bg-surface-2">
            Save
          </button>
          {priceUsd != null ? (
            <button type="button" disabled={busy} onClick={() => save(null)} className="min-h-7 px-1.5 text-[11px] text-muted hover:text-fg">
              Clear
            </button>
          ) : null}
          <button type="button" onClick={() => setEditing(false)} className="min-h-7 px-1.5 text-[11px] text-muted hover:text-fg">
            Cancel
          </button>
        </form>
      ) : (
        <button type="button" onClick={() => setEditing(true)} className="text-[11px] text-accent underline underline-offset-2">
          {priceUsd != null ? "Change fee" : "Set monthly fee"}
        </button>
      )}
    </div>
  );
}

function KeyRow({ kind, entry, onError }: { readonly kind: KeyKind; readonly entry: GeminiKey | MetaKey | VercelKey | FireworksKey; readonly onError: (message: string) => void }) {
  const { hub } = useHub();
  const now = useNow(15_000);
  const trackingStartedAt = hub.data?.trackingStartedAt;
  const removeMutation = useMutation<unknown, ApiError, void>({
    mutationFn: () =>
      kind === "gemini"
        ? apiQueryFn(removeGeminiKey(entry.id))
        : kind === "meta"
          ? apiQueryFn(removeMetaKey(entry.id))
          : kind === "vercel"
            ? apiQueryFn(removeVercelKey(entry.id))
            : apiQueryFn(removeFireworksKey(entry.id)),
    onSuccess: () => {
      onError("");
      hub.refresh();
    },
    onError: (failure) => onError(`Remove failed: ${errorMessage(failure)}`),
  });
  const busy = removeMutation.isPending;
  const remove = async () => {
    if (!window.confirm(`Remove this ${KEY_KINDS[kind].label} (${entry.hint})? Its models stop working immediately.`)) return;
    removeMutation.mutate();
  };
  return (
    <li className="flex flex-wrap items-center justify-between gap-x-3 gap-y-2 px-4 py-3">
      <div className="min-w-0">
        <div className="break-all font-medium">{entry.hint}</div>
        <div className="mt-0.5 flex flex-wrap items-center gap-x-2 gap-y-0.5 text-[12px] text-muted">
          <span>{KEY_KINDS[kind].label}</span>
          {kind === "fireworks" ? null : <CostEstimate provider={kind} usage={entry.token_usage} />}
          <ProviderLinks provider={kind} />
        </div>
        {kind === "fireworks" ? (
          <PlanFeeControl
            accountId={entry.id}
            priceUsd={(entry as FireworksKey).plan_price_usd}
            estimate={estimateAccountCost(entry.token_usage, "fireworks")}
            months={billingMonthsElapsed(trackingStartedAt, now)}
            planMeta={{ provider: "fireworks", planName: (entry as FireworksKey).plan_name }}
            onError={onError}
          />
        ) : null}
      </div>
      <Button variant="danger" busy={busy} onClick={() => void remove()} className="min-h-8 px-2">
        <Trash2 aria-hidden className="size-3.5" />
        Remove
      </Button>
    </li>
  );
}

/** One OMP Pass subscription row: live Stencil Cloud quota windows, plan status and API-equivalent usage. */
function StencilSubscriptionRow({ entry, now, onError }: { readonly entry: StencilKey; readonly now: number; readonly onError: (message: string) => void }) {
  const { hub } = useHub();
  const health = healthOf(entry.health ?? "ok");
  const estimate = estimateAccountCost(entry.token_usage, "stencil");
  const hasUsage = (entry.token_usage?.requests ?? 0) > 0;
  const months = billingMonthsElapsed(hub.data?.trackingStartedAt, now);
  const removeMutation = useMutation<unknown, ApiError, void>({
    mutationFn: () => apiQueryFn(removeStencilKey(entry.id)),
    onSuccess: () => {
      onError("");
      hub.refresh();
    },
    onError: (failure) => onError(`Remove failed: ${errorMessage(failure)}`),
  });
  const busy = removeMutation.isPending;
  const remove = async () => {
    if (!window.confirm(`Remove this OMP Pass (${entry.hint})? Its models and Spotlight stop working immediately.`)) return;
    removeMutation.mutate();
  };
  return (
    <li className="px-4 py-3">
      <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-2">
        <div className="flex min-w-0 items-center gap-2">
          <StatusDot tone={health.tone} />
          <span className="break-all font-medium">{entry.hint}</span>
          <span className="shrink-0 text-[12px] text-muted">
            {entry.plan_name ? entry.plan_name : "OMP Pass"}
            {entry.plan_status ? ` · ${entry.plan_status}` : ""}
          </span>
          {health.tone !== "ok" ? <StatusDot tone={health.tone} label={health.label} /> : null}
        </div>
        <div className="flex shrink-0 items-center gap-1.5">
          <ProviderLinks provider="stencil" />
          <Button variant="danger" busy={busy} onClick={() => void remove()} className="min-h-8 px-2">
            <Trash2 aria-hidden className="size-3.5" />
            Remove
          </Button>
        </div>
      </div>
      {entry.health_detail ? <p className="mt-1 pl-3.5 text-[12px] text-warn">{entry.health_detail}</p> : null}
      <div className="mt-2 pl-3.5">
        <AccountQuotaStrip
          account={{
            provider: "stencil",
            quota_windows: entry.quota_windows,
            quota_observed_at: entry.quota_observed_at,
            quota_error: entry.quota_error,
          }}
          now={now}
        />
      </div>
      {entry.plan_exempt ? <p className="mt-1 pl-3.5 text-[11px] text-muted">Usage on this account is not metered.</p> : null}
      {hasUsage && estimate.status !== "unavailable" ? (
        <PlanFeeControl
          accountId={entry.id}
          priceUsd={entry.plan_price_usd}
          estimate={estimate}
          months={months}
          planMeta={{
            provider: "stencil",
            planName: entry.plan_name,
            planStatus: entry.plan_status,
            planExempt: entry.plan_exempt,
            healthDetail: entry.health_detail,
          }}
          onError={onError}
        />
      ) : null}
    </li>
  );
}

/** One Fireworks Nexus subscription row: health, plan status, region endpoint and API-equivalent usage. */
function FireworksSubscriptionRow({ entry, now, onError }: { readonly entry: FireworksKey; readonly now: number; readonly onError: (message: string) => void }) {
  const { hub } = useHub();
  const health = healthOf(entry.health ?? "ok");
  const estimate = estimateAccountCost(entry.token_usage, "fireworks");
  const months = billingMonthsElapsed(hub.data?.trackingStartedAt, now);
  const removeMutation = useMutation<unknown, ApiError, void>({
    mutationFn: () => apiQueryFn(removeFireworksKey(entry.id)),
    onSuccess: () => {
      onError("");
      hub.refresh();
    },
    onError: (failure) => onError(`Remove failed: ${errorMessage(failure)}`),
  });
  const busy = removeMutation.isPending;
  const remove = async () => {
    if (!window.confirm(`Remove this Fireworks Nexus key (${entry.hint})? Its models stop working immediately.`)) return;
    removeMutation.mutate();
  };
  return (
    <li className="px-4 py-3">
      <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-2">
        <div className="flex min-w-0 items-center gap-2">
          <StatusDot tone={health.tone} />
          <span className="break-all font-medium">{entry.hint}</span>
          <span className="shrink-0 text-[12px] text-muted">
            {entry.plan_name ? entry.plan_name : "Fireworks Nexus"}
            {entry.plan_status ? ` · ${entry.plan_status}` : ""}
          </span>
          {entry.disabled ? <span className="shrink-0 text-[12px] text-muted">· Disabled</span> : null}
          {health.tone !== "ok" ? <StatusDot tone={health.tone} label={health.label} /> : null}
        </div>
        <div className="flex shrink-0 items-center gap-1.5">
          <ProviderLinks provider="fireworks" />
          <Button variant="danger" busy={busy} onClick={() => void remove()} className="min-h-8 px-2">
            <Trash2 aria-hidden className="size-3.5" />
            Remove
          </Button>
        </div>
      </div>
      {entry.base_url ? (
        <p className="mt-1 pl-3.5 font-mono tnum text-[11px] text-muted">{entry.base_url}</p>
      ) : null}
      {entry.health_detail ? <p className="mt-1 pl-3.5 text-[12px] text-warn">{entry.health_detail}</p> : null}
      {entry.disabled ? <p className="mt-1 pl-3.5 text-[11px] text-muted">This key is disabled; its models are skipped.</p> : null}
      <PlanFeeControl
        accountId={entry.id}
        priceUsd={entry.plan_price_usd}
        estimate={estimate}
        months={months}
        planMeta={{
          provider: "fireworks",
          planName: entry.plan_name,
          planStatus: entry.plan_status,
          healthDetail: entry.health_detail,
        }}
        onError={onError}
      />
    </li>
  );
}

/** Fireworks Nexus connects with the fw_ Nexus API key issued by the plan. */
function FireworksConnectForm({ onClose, onError }: { readonly onClose: () => void; readonly onError: (message: string) => void }) {
  const { hub } = useHub();
  const [key, setKey] = useState("");
  const [region, setRegion] = useState<FireworksRegion>("global");
  const addMutation = useMutation<unknown, ApiError, string>({
    mutationFn: (value) => apiQueryFn(addFireworksKey(value, FIREWORKS_REGION_BASE_URL[region])),
    onSuccess: () => {
      setKey("");
      onError("");
      onClose();
      hub.refresh();
    },
    onError: (failure) => onError(`Could not add the Fireworks Nexus key: ${errorMessage(failure)}`),
  });
  const busy = addMutation.isPending;
  const add = async (event: FormEvent) => {
    event.preventDefault();
    addMutation.mutate(key.trim());
  };
  return (
    <form onSubmit={(e) => void add(e)} className="mt-4 grid gap-2 border-t border-line pt-4">
      <p className="text-[12px] text-muted">
        Paste the Fireworks Nexus key (<code className="tnum">fw_…</code>) from your Nexus subscription. Nexus accounts and keys are
        separate from app.fireworks.ai platform keys. US residency keys use <code className="tnum">us.api.fireworks.ai</code>.{" "}
        <a className="text-accent underline underline-offset-2" href="https://nexus.fireworks.ai/settings/api-keys" target="_blank" rel="noopener noreferrer">
          Fireworks Nexus API keys
        </a>
      </p>
      <div className="flex flex-col gap-2 sm:flex-row">
        <div className="flex flex-col gap-1">
          <label htmlFor="plan-fireworks-region" className="text-[12px] font-medium text-fg">
            Region
          </label>
          <select
            id="plan-fireworks-region"
            value={region}
            onChange={(e) => setRegion(e.target.value as FireworksRegion)}
            className="min-h-9 rounded border border-line-strong bg-surface px-2 text-[13px] text-fg"
          >
            <option value="global">Global (api.fireworks.ai)</option>
            <option value="us">US (us.api.fireworks.ai)</option>
          </select>
        </div>
        <Input
          id="plan-fireworks-key"
          label="Fireworks Nexus key"
          type="password"
          placeholder="fw_…"
          autoComplete="off"
          autoCapitalize="none"
          spellCheck={false}
          required
          value={key}
          onChange={(e) => setKey(e.target.value)}
        />
        <Button type="submit" variant="primary" busy={busy}>
          Connect
        </Button>
      </div>
    </form>
  );
}

/** OMP Pass connects with the sk-omp key Stencil Cloud issues for the subscription. */
function StencilConnectForm({ onClose, onError }: { readonly onClose: () => void; readonly onError: (message: string) => void }) {
  const { hub } = useHub();
  const [key, setKey] = useState("");
  const addMutation = useMutation<unknown, ApiError, string>({
    mutationFn: (value) => apiQueryFn(addStencilKey(value)),
    onSuccess: () => {
      setKey("");
      onError("");
      onClose();
      hub.refresh();
    },
    onError: (failure) => onError(`Could not add the OMP Pass: ${errorMessage(failure)}`),
  });
  const busy = addMutation.isPending;
  const add = async (event: FormEvent) => {
    event.preventDefault();
    addMutation.mutate(key.trim());
  };
  return (
    <form onSubmit={(e) => void add(e)} className="mt-4 grid gap-2 border-t border-line pt-4">
      <p className="text-[12px] text-muted">
        Paste the OMP Pass key (<code className="tnum">sk-omp-…</code>) from your Stencil Cloud subscription. The hub shares the plan&apos;s
        5-hour and weekly allowance across every machine, exposes models as <code className="tnum">stencil/&lt;vendor&gt;/&lt;model&gt;</code>, and powers{" "}
        <code className="tnum">/v1/spotlight</code>.{" "}
        <a className="text-accent underline underline-offset-2" href="https://omp.sh/" target="_blank" rel="noopener noreferrer">
          OMP Pass
        </a>
      </p>
      <div className="flex flex-col gap-2 sm:flex-row">
        <Input
          id="stencil-key"
          label="OMP Pass key"
          type="password"
          placeholder="sk-omp-…"
          autoComplete="off"
          autoCapitalize="none"
          spellCheck={false}
          required
          value={key}
          onChange={(e) => setKey(e.target.value)}
        />
        <Button type="submit" variant="primary" busy={busy}>
          Connect
        </Button>
      </div>
    </form>
  );
}

function CompatRow({ entry }: { readonly entry: CompatProvider }) {
  const keys = entry.keys ?? 0;
  return (
    <li className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1 px-4 py-3">
      <div className="min-w-0">
        <div className="font-medium">{entry.name}</div>
        <div className="tnum truncate text-[12px] text-muted">{entry.base_url || "OpenAI-compatible"}</div>
      </div>
      <div className="flex shrink-0 items-center gap-3 text-[12px] text-muted">
        <CostEstimate provider={entry.name} usage={entry.token_usage} />
        <ProviderLinks provider={entry.name} />
        <span className="tnum">{keys} {keys === 1 ? "key" : "keys"}</span>
      </div>
    </li>
  );
}

function AccountRow({ account, now }: { readonly account: Account; readonly now: number }) {
  const { start } = useFlow();
  const { hub } = useHub();
  const [expanded, setExpanded] = useState(false);
  const [resetError, setResetError] = useState("");
  const months = billingMonthsElapsed(hub.data?.trackingStartedAt, now);
  const health = healthOf(account.health);
  const loginProvider = PROVIDER_LOGIN[account.provider];
  const urgent = needsSignIn(account);
  const cooling = Boolean(account.next_retry_after) || account.health === "limited";
  const estimate = estimateAccountCost(account.token_usage, account.provider);
  const hasUsage = (account.token_usage?.requests ?? 0) > 0;

  const resetMutation = useMutation<unknown, ApiError, string>({
    mutationFn: (authIndex) => apiQueryFn(resetCooldown(authIndex)),
    onSuccess: () => {
      hub.refresh();
      setResetError("");
    },
    onError: (failure) => setResetError(`Reset failed: ${errorMessage(failure)}`),
  });
  const resetting = resetMutation.isPending;

  const reset = async () => {
    if (!account.auth_index) return;
    resetMutation.mutate(account.auth_index);
  };

  return (
    <li className="px-4 py-3">
      <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-2">
        <button
          type="button"
          onClick={() => setExpanded((v) => !v)}
          aria-expanded={expanded}
          className="flex min-w-0 flex-1 items-center gap-2 text-left"
        >
          <StatusDot tone={health.tone} />
          <span className="truncate font-medium">{accountTitle(account)}</span>
          <span className="shrink-0 text-[12px] text-muted">{providerLabel(account.provider)}</span>
          {health.tone !== "ok" ? <StatusDot tone={health.tone} label={health.label} /> : null}
          <ChevronDown aria-hidden className={`ml-auto size-3.5 shrink-0 text-muted transition-transform duration-150 ${expanded ? "rotate-180" : ""}`} />
        </button>
        <div className="flex shrink-0 items-center gap-1.5">
          {loginProvider && account.can_refresh !== false ? (
            <Button variant={urgent ? "primary" : "ghost"} onClick={() => start(loginProvider, account.name ?? account.id, accountTitle(account))}>
              <LogIn aria-hidden className="size-3.5" />
              {urgent ? "Sign in again" : "Re-auth"}
            </Button>
          ) : null}
          {cooling && account.auth_index ? (
            <Button variant="ghost" busy={resetting} onClick={() => void reset()} title="Clear the retry wait after resetting usage upstream">
              <RotateCcw aria-hidden className="size-3.5" />
              Reset
            </Button>
          ) : null}
        </div>
      </div>
      {account.health_detail ? <p className="mt-1 pl-3.5 text-[12px] text-warn">{account.health_detail}</p> : null}
      <div className="mt-2 pl-3.5">
        <AccountQuotaStrip account={account} now={now} />
      </div>
      {hasUsage || account.plan_price_usd != null ? (
        <PlanFeeControl
          accountId={account.id}
          priceUsd={account.plan_price_usd}
          estimate={estimate}
          months={months}
          planMeta={{ provider: account.provider, planName: account.plan_name, healthDetail: account.health_detail }}
          onError={setResetError}
        />
      ) : null}
      {expanded ? (
        <div className="mt-3 grid gap-2 pl-3.5 text-[12px] text-muted">
          <div className="flex flex-wrap gap-x-3 gap-y-1">
            <QuotaAsOf account={account} now={now} />
            {account.provider === "google-ai-ultra" ? <ProviderLinks provider={account.provider} /> : null}
          </div>
          {!(loginProvider && account.can_refresh !== false) && urgent ? (
            <p>Fixed token: replace it with a new one (Claude: <code className="tnum">claude setup-token</code> and <code className="tnum">-claude-setup-token</code> on the hub), or remove it and connect the subscription.</p>
          ) : null}
        </div>
      ) : null}
      {resetError ? <ErrorNote>{resetError}</ErrorNote> : null}
    </li>
  );
}

function ConnectPanel({ onClose, onError }: { readonly onClose: () => void; readonly onError: (message: string) => void }) {
  const { hub } = useHub();
  const { start } = useFlow();
  const [tab, setTab] = useState<"plan" | "key">("plan");
  const [agyOpen, setAgyOpen] = useState(false);
  const [stencilOpen, setStencilOpen] = useState(false);
  const [fireworksOpen, setFireworksOpen] = useState(false);
  const [keyKind, setKeyKind] = useState<KeyKind | null>(null);
  const [key, setKey] = useState("");
  const [fireworksRegion, setFireworksRegion] = useState<FireworksRegion>("global");

  const addMutation = useMutation<unknown, ApiError, { kind: KeyKind; value: string }>({
    mutationFn: ({ kind, value }) => {
      if (kind === "meta") return apiQueryFn(addMetaKey(value));
      if (kind === "vercel") return apiQueryFn(addVercelKey(value));
      if (kind === "fireworks") return apiQueryFn(addFireworksKey(value, FIREWORKS_REGION_BASE_URL[fireworksRegion]));
      return apiQueryFn(addGeminiKey(value));
    },
    onSuccess: () => {
      setKey("");
      onError("");
      setKeyKind(null);
      hub.refresh();
    },
    onError: (failure, variables) => onError(`Could not add the ${KEY_KINDS[variables.kind].label}: ${errorMessage(failure)}`),
  });
  const busy = addMutation.isPending;

  const add = async (event: FormEvent) => {
    event.preventDefault();
    if (!keyKind) return;
    addMutation.mutate({ kind: keyKind, value: key.trim() });
  };

  return (
    <Card className="mb-4 scroll-mt-16">
      <div className="flex items-center justify-between gap-2">
        <div className="inline-flex rounded-md border border-line bg-bg p-0.5" role="tablist" aria-label="Connect type">
          {(["plan", "key"] as const).map((t) => (
            <button
              key={t}
              type="button"
              role="tab"
              aria-selected={tab === t}
              onClick={() => setTab(t)}
              className={`min-h-8 rounded px-3 text-[13px] font-medium transition-colors duration-150 ${tab === t ? "bg-surface text-fg" : "text-muted hover:text-fg"}`}
            >
              {t === "plan" ? "Subscription plan" : "API key"}
            </button>
          ))}
        </div>
        <Button variant="ghost" onClick={onClose} aria-label="Close connect panel" className="px-2">
          <X aria-hidden className="size-4" />
        </Button>
      </div>

      {tab === "plan" ? (
        fireworksOpen ? (
          <FireworksConnectForm onClose={() => setFireworksOpen(false)} onError={onError} />
        ) : agyOpen ? (
          <div className="mt-4">
            <AgyCard title="Google Antigravity (agy)" subtitle="Gemini models through agy on the hub box." />
          </div>
        ) : stencilOpen ? (
          <StencilConnectForm onClose={() => setStencilOpen(false)} onError={onError} />
        ) : (
          <ul className="mt-3 grid gap-1">
            {PROVIDERS.map((p) => (
              <li key={p.id} className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1 rounded-md px-2 py-2 hover:bg-surface-2">
                <div className="min-w-0">
                  <div className="text-[13px] font-medium">{p.label}</div>
                  <div className="text-[12px] text-muted">{p.hint}</div>
                </div>
                <Button
                  variant="secondary"
                  onClick={() => {
                    if (p.id === "agy") setAgyOpen(true);
                    else if (p.id === "stencil") setStencilOpen(true);
                    else if (p.id === "fireworks") setFireworksOpen(true);
                    else {
                      start(p.id);
                      onClose();
                    }
                  }}
                >
                  {p.id === "stencil" || p.id === "fireworks" ? "Connect" : "Sign in"}
                </Button>
              </li>
            ))}
          </ul>
        )
      ) : (
        <>
          <div className="mt-3 flex flex-wrap gap-1.5">
            {(Object.keys(KEY_KINDS) as KeyKind[]).map((k) => (
              <button
                key={k}
                type="button"
                aria-pressed={keyKind === k}
                onClick={() => {
                  setKeyKind(keyKind === k ? null : k);
                  setKey("");
                  onError("");
                }}
                className={`min-h-8 rounded-md border px-2.5 text-[13px] font-medium transition-colors duration-150 ${
                  keyKind === k ? "border-accent bg-accent text-accent-fg" : "border-line-strong bg-surface text-fg hover:bg-surface-2"
                }`}
              >
                {KEY_KINDS[k].label}
              </button>
            ))}
          </div>
          {keyKind ? (
            <form onSubmit={(e) => void add(e)} className="mt-3 grid gap-2 border-t border-line pt-3">
              <p className="text-[12px] text-muted">
                {KEY_KINDS[keyKind].note}{" "}
                <a className="text-accent underline underline-offset-2" href={KEY_KINDS[keyKind].docs} target="_blank" rel="noopener noreferrer">
                  Get a key
                </a>
              </p>
              {keyKind === "fireworks" ? (
                <div className="flex flex-col gap-1">
                  <label htmlFor="fireworks-region" className="text-[12px] font-medium text-fg">
                    Region
                  </label>
                  <select
                    id="fireworks-region"
                    value={fireworksRegion}
                    onChange={(e) => setFireworksRegion(e.target.value as FireworksRegion)}
                    className="min-h-9 rounded border border-line-strong bg-surface px-2 text-[13px] text-fg"
                  >
                    <option value="global">Global (api.fireworks.ai)</option>
                    <option value="us">US (us.api.fireworks.ai)</option>
                  </select>
                </div>
              ) : null}
              <div className="flex flex-col gap-2 sm:flex-row">
                <Input
                  id={KEY_KINDS[keyKind].id}
                  label={KEY_KINDS[keyKind].label}
                  type="password"
                  placeholder={KEY_KINDS[keyKind].placeholder}
                  autoComplete="off"
                  autoCapitalize="none"
                  spellCheck={false}
                  required
                  value={key}
                  onChange={(e) => setKey(e.target.value)}
                />
                <Button type="submit" variant="primary" busy={busy}>
                  Add key
                </Button>
              </div>
            </form>
          ) : null}
        </>
      )}
    </Card>
  );
}

/** agy on the hub box signs in outside the OAuth flow: folded behind a button to keep the page quiet. */
function AgySection() {
  const [open, setOpen] = useState(false);
  if (!open) {
    return (
      <Button variant="ghost" onClick={() => setOpen(true)} className="px-1">
        <LogIn aria-hidden className="size-3.5" />
        Sign in to agy on the hub box
      </Button>
    );
  }
  return (
    <div className="px-4 py-3">
      <AgyCard title="Antigravity CLI (agy)" subtitle="The agy installed on the hub box for your terminal and agents." />
    </div>
  );
}

function DeviceApprovalCard() {
  const { hub: resource } = useHub();
  const [userCode, setUserCode] = useState("");
  const [lookup, setLookup] = useState<DeviceLoginLookup | undefined>(undefined);
  const [machineName, setMachineName] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [done, setDone] = useState("");

  const load = async (raw: string) => {
    const code = raw.trim().toUpperCase();
    if (!code) return;
    setError("");
    setDone("");
    setBusy(true);
    const result = await run(lookupDevice(code));
    setBusy(false);
    if (Result.isSuccess(result)) {
      setLookup(result.success);
      if (result.success.name) setMachineName(result.success.name);
    } else {
      setLookup(undefined);
      setError(`No pending sign-in for ${code}: ${errorMessage(result.failure)}`);
    }
  };

  useEffect(() => {
    const code = new URLSearchParams(window.location.search).get("code");
    if (!code) return;
    const normalized = code.trim().toUpperCase();
    setUserCode(normalized);
    void load(normalized);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  const approve = async (event: FormEvent) => {
    event.preventDefault();
    if (!lookup) return;
    setBusy(true);
    const result = await run(approveDevice(lookup.user_code, machineName.trim().toLowerCase()));
    setBusy(false);
    if (Result.isSuccess(result)) {
      setDone(`Approved ${lookup.user_code} for ${machineName.trim().toLowerCase()}. The terminal will finish signing in.`);
      setLookup(undefined);
      resource.refresh();
    } else {
      setError(`Approve failed: ${errorMessage(result.failure)}`);
    }
  };

  const deny = async () => {
    if (!lookup) return;
    setBusy(true);
    const result = await run(denyDevice(lookup.user_code));
    setBusy(false);
    if (Result.isSuccess(result)) {
      setDone(`Denied ${lookup.user_code}.`);
      setLookup(undefined);
    } else {
      setError(`Deny failed: ${errorMessage(result.failure)}`);
    }
  };

  return (
    <Card className="mb-4">
      <h2 className="font-medium">Approve a terminal sign-in</h2>
      <p className="mt-1 text-[12px] text-muted">
        Run <code className="font-mono">cliproxy-login</code> on a machine, then approve the code it shows here.
      </p>
      <form
        className="mt-3 flex flex-col gap-2 sm:flex-row"
        onSubmit={(e) => {
          e.preventDefault();
          void load(userCode);
        }}
      >
        <Input
          id="device-code"
          label="Code"
          type="text"
          placeholder="XXXX-XXXX"
          autoCapitalize="characters"
          autoComplete="off"
          spellCheck={false}
          value={userCode}
          onChange={(e) => setUserCode(e.target.value)}
        />
        <Button type="submit" variant="secondary" busy={busy}>
          Look up
        </Button>
      </form>
      {error ? (
        <div className="mt-3">
          <ErrorNote>{error}</ErrorNote>
        </div>
      ) : null}
      {done ? <p className="mt-3 text-[13px] text-ok">{done}</p> : null}
      {lookup ? (
        <form className="mt-3 grid gap-3 border-t border-line pt-3" onSubmit={(e) => void approve(e)}>
          <p className="text-[13px]">
            Code <code className="font-mono">{lookup.user_code}</code> is {lookup.state}
            {lookup.expires_at ? ` (expires ${local(lookup.expires_at)})` : ""}.
          </p>
          <Input
            id="device-name"
            label="Machine name"
            type="text"
            placeholder="laptop"
            required
            maxLength={24}
            value={machineName}
            onChange={(e) => setMachineName(e.target.value)}
          />
          <div className="flex flex-wrap gap-2">
            <Button type="submit" variant="primary" busy={busy}>
              Approve
            </Button>
            <Button type="button" variant="danger" busy={busy} onClick={() => void deny()}>
              Deny
            </Button>
          </div>
        </form>
      ) : null}
    </Card>
  );
}

export function SubscriptionsView() {
  const hub = useHubData();
  const now = useNow(15_000);
  const [connecting, setConnecting] = useState(false);
  const [error, setError] = useState("");

  const accountsByProvider = new Map<string, Account[]>();
  let agyHost: Account | undefined;
  for (const account of hub.accounts) {
    if (account.provider === "agy-host") {
      agyHost = account;
      continue;
    }
    const list = accountsByProvider.get(account.provider);
    if (list) list.push(account);
    else accountsByProvider.set(account.provider, [account]);
  }

  const empty =
    hub.accounts.length === 0 &&
    hub.geminiKeys.length === 0 &&
    hub.metaKeys.length === 0 &&
    hub.vercelKeys.length === 0 &&
    hub.fireworksKeys.length === 0 &&
    hub.stencilKeys.length === 0 &&
    hub.compatProviders.length === 0;

  return (
    <>
      <PageHeading title="Accounts" sub="Plans and API keys the hub routes through">
        <Button variant="primary" onClick={() => setConnecting((v) => !v)} aria-expanded={connecting}>
          {connecting ? <X aria-hidden className="size-4" /> : <Plus aria-hidden className="size-4" />}
          {connecting ? "Close" : "Connect"}
        </Button>
      </PageHeading>

      <DeviceApprovalCard />
      {connecting ? <ConnectPanel onClose={() => setConnecting(false)} onError={setError} /> : null}
      {error ? (
        <div className="mb-3">
          <ErrorNote>{error}</ErrorNote>
        </div>
      ) : null}

      {empty && !connecting ? (
        <Empty title="Nothing connected yet">Use Connect above to sign in to a plan or add an API key.</Empty>
      ) : null}

      {[...accountsByProvider].map(([provider, list]) => {
        const sorted = [...list].sort((a, b) => Number(needsSignIn(b)) - Number(needsSignIn(a)));
        return (
          <section key={provider}>
            <div className="mb-2 mt-6 flex items-baseline justify-between gap-2">
              <h2 className="text-[11px] font-semibold uppercase tracking-[0.08em] text-muted">{providerLabel(provider)}</h2>
              <span className="tnum text-[11px] text-muted">{list.length}</span>
            </div>
            <Panel>
              <ul className="divide-y divide-line">
                {sorted.map((a) => (
                  <AccountRow key={a.id} account={a} now={now} />
                ))}
              </ul>
            </Panel>
          </section>
        );
      })}

      {agyHost ? (
        <section>
          <div className="mb-2 mt-6 flex items-baseline justify-between gap-2">
            <h2 className="text-[11px] font-semibold uppercase tracking-[0.08em] text-muted">Local host agy</h2>
            <span className="tnum text-[11px] text-muted">1</span>
          </div>
          <Panel>
            <ul className="divide-y divide-line">
              <AccountRow account={agyHost} now={now} />
            </ul>
          </Panel>
          <div className="mt-2">
            <AgySection />
          </div>
        </section>
      ) : null}

      {hub.geminiKeys.length > 0 ? (
        <section>
          <div className="mb-2 mt-6 flex items-baseline justify-between gap-2">
            <h2 className="text-[11px] font-semibold uppercase tracking-[0.08em] text-muted">Gemini API keys</h2>
            <span className="tnum text-[11px] text-muted">{hub.geminiKeys.length}</span>
          </div>
          <Panel>
            <ul className="divide-y divide-line">
              {hub.geminiKeys.map((entry) => (
                <KeyRow key={entry.id} kind="gemini" entry={entry} onError={setError} />
              ))}
            </ul>
          </Panel>
        </section>
      ) : null}

      {hub.metaKeys.length > 0 ? (
        <section>
          <div className="mb-2 mt-6 flex items-baseline justify-between gap-2">
            <h2 className="text-[11px] font-semibold uppercase tracking-[0.08em] text-muted">Meta API keys</h2>
            <span className="tnum text-[11px] text-muted">{hub.metaKeys.length}</span>
          </div>
          <Panel>
            <ul className="divide-y divide-line">
              {hub.metaKeys.map((entry) => (
                <KeyRow key={entry.id} kind="meta" entry={entry} onError={setError} />
              ))}
            </ul>
          </Panel>
        </section>
      ) : null}

      {hub.vercelKeys.length > 0 ? (
        <section>
          <div className="mb-2 mt-6 flex items-baseline justify-between gap-2">
            <h2 className="text-[11px] font-semibold uppercase tracking-[0.08em] text-muted">Vercel AI Gateway keys</h2>
            <span className="tnum text-[11px] text-muted">{hub.vercelKeys.length}</span>
          </div>
          <Panel>
            <ul className="divide-y divide-line">
              {hub.vercelKeys.map((entry) => (
                <KeyRow key={entry.id} kind="vercel" entry={entry} onError={setError} />
              ))}
            </ul>
          </Panel>
        </section>
      ) : null}

      {hub.fireworksKeys.length > 0 ? (
        <section>
          <div className="mb-2 mt-6 flex items-baseline justify-between gap-2">
            <h2 className="text-[11px] font-semibold uppercase tracking-[0.08em] text-muted">Fireworks Nexus keys</h2>
            <span className="tnum text-[11px] text-muted">{hub.fireworksKeys.length}</span>
          </div>
          <Panel>
            <ul className="divide-y divide-line">
              {hub.fireworksKeys.map((entry) => (
                <FireworksSubscriptionRow key={entry.id} entry={entry} now={now} onError={setError} />
              ))}
            </ul>
          </Panel>
        </section>
      ) : null}

      {hub.stencilKeys.length > 0 ? (
        <section>
          <div className="mb-2 mt-6 flex items-baseline justify-between gap-2">
            <h2 className="text-[11px] font-semibold uppercase tracking-[0.08em] text-muted">OMP Pass</h2>
            <span className="tnum text-[11px] text-muted">{hub.stencilKeys.length}</span>
          </div>
          <Panel>
            <ul className="divide-y divide-line">
              {hub.stencilKeys.map((entry) => (
                <StencilSubscriptionRow key={entry.id} entry={entry} now={now} onError={setError} />
              ))}
            </ul>
          </Panel>
        </section>
      ) : null}

      {hub.compatProviders.length > 0 ? (
        <section>
          <div className="mb-2 mt-6 flex items-baseline justify-between gap-2">
            <h2 className="text-[11px] font-semibold uppercase tracking-[0.08em] text-muted">OpenAI-compatible</h2>
            <span className="tnum text-[11px] text-muted">{hub.compatProviders.length}</span>
          </div>
          <Panel>
            <ul className="divide-y divide-line">
              {hub.compatProviders.map((entry) => (
                <CompatRow key={entry.id} entry={entry} />
              ))}
            </ul>
          </Panel>
        </section>
      ) : null}
    </>
  );
}
