// Client-side API-equivalent cost estimates for API-key providers. Rates are list prices in
// USD per 1M tokens, last checked 2026-12-18 against each provider's pricing page.
// Fireworks Nexus is a monthly subscription plan (not serverless/pay-as-you-go).
// Dynamic prices returned by model discovery (OpenGateway, Vercel AI Gateway) take
// precedence over this table.

export interface ModelPrice {
  readonly input: number;
  readonly output: number;
  readonly cacheRead?: number;
  readonly cacheWrite?: number;
}

/** Per-model usage as returned by /observability/hub (models[]). */
export interface UsageModel {
  readonly model: string;
  readonly requests?: number | null;
  readonly input_tokens?: number | null;
  readonly output_tokens?: number | null;
  readonly cache_read_tokens?: number | null;
  readonly cache_write_tokens?: number | null;
  readonly pricing?: {
    readonly input?: number | null;
    readonly output?: number | null;
    readonly cache_read?: number | null;
    readonly cache_write?: number | null;
  } | null;
}

/** Subset of hubstats.TokenUsage needed to estimate cost. */
export interface UsageForCost {
  readonly requests?: number | null;
  readonly input_tokens?: number | null;
  readonly output_tokens?: number | null;
  readonly cache_read_tokens?: number | null;
  readonly cache_write_tokens?: number | null;
  readonly models?: ReadonlyArray<UsageModel> | null;
}

export type ProviderKind = "gemini" | "meta" | "vercel" | "fireworks" | "stencil" | "opengateway" | "openrouter" | "claude" | "agy";

export interface ProviderLink {
  readonly label: string;
  readonly href: string;
}

export interface ProviderLinks {
  readonly name: string;
  readonly console?: ProviderLink;
  readonly pricing?: ProviderLink;
}

/** Map a raw provider/key label to a known provider kind, or undefined when unsupported. */
export function providerKind(raw: string | null | undefined): ProviderKind | undefined {
  const value = (raw ?? "").toLowerCase();
  if (value.includes("opengateway")) return "opengateway";
  if (value.includes("openrouter")) return "openrouter";
  if (value.includes("fireworks")) return "fireworks";
  if (value.includes("stencil") || value.includes("omp pass")) return "stencil";
  if (value.includes("vercel")) return "vercel";
  if (value.includes("meta")) return "meta";
  if (value.includes("google-ai-ultra") || value.includes("google ai ultra")) return "gemini";
  if (value.includes("gemini")) return "gemini";
  if (value.includes("claude") || value.includes("anthropic")) return "claude";
  if (value.includes("agy") || value.includes("antigravity")) return "agy";
  return undefined;
}

/**
 * Hardcoded provider console and pricing links. Never derived from base_url or any
 * server-supplied field, so only allowlisted https:// URLs can reach an anchor href.
 */
export const PROVIDER_LINKS: Readonly<Record<ProviderKind, ProviderLinks>> = {
  gemini: {
    name: "Google AI Studio",
    console: { label: "Usage", href: "https://aistudio.google.com/usage" },
    pricing: { label: "Pricing", href: "https://ai.google.dev/gemini-api/docs/pricing" },
  },
  meta: {
    name: "Meta Model API",
    console: { label: "Console", href: "https://dev.meta.ai/" },
    pricing: { label: "Pricing", href: "https://dev.meta.ai/docs/pricing-rate-limits" },
  },
  vercel: {
    name: "Vercel AI Gateway",
    console: { label: "Console", href: "https://vercel.com/dashboard/ai-gateway" },
    pricing: { label: "Pricing", href: "https://vercel.com/docs/ai-gateway/pricing" },
  },
  fireworks: {
    name: "Fireworks Nexus",
    console: { label: "Billing", href: "https://nexus.fireworks.ai/settings/billing" },
    pricing: { label: "Nexus plans", href: "https://nexus.fireworks.ai/plans" },
  },
  stencil: {
    name: "OMP Pass",
    console: { label: "Account", href: "https://cloud.stencil.so/" },
    pricing: { label: "Pricing", href: "https://cloud.stencil.so/" },
  },
  opengateway: {
    name: "OpenGateway",
    console: { label: "Console", href: "https://opengateway.ai/dashboard" },
    pricing: { label: "Models & pricing", href: "https://opengateway.ai/models" },
  },
  openrouter: {
    name: "OpenRouter",
    console: { label: "Credits", href: "https://openrouter.ai/settings/credits" },
    pricing: { label: "Models & pricing", href: "https://openrouter.ai/models" },
  },
  claude: {
    name: "Claude",
    console: { label: "Console", href: "https://console.anthropic.com/" },
    pricing: { label: "Pricing", href: "https://www.anthropic.com/pricing" },
  },
  agy: {
    name: "Google Antigravity",
    console: { label: "Console", href: "https://antigravity.google/" },
    pricing: { label: "Pricing", href: "https://antigravity.google/pricing/" },
  },
};

export function providerLinks(raw: string | null | undefined): ProviderLinks | undefined {
  const kind = providerKind(raw);
  if (!kind) return undefined;
  const links = PROVIDER_LINKS[kind];
  return {
    name: links.name,
    console: links.console && isHttpsUrl(links.console.href) ? links.console : undefined,
    pricing: links.pricing && isHttpsUrl(links.pricing.href) ? links.pricing : undefined,
  };
}

export function isHttpsUrl(href: string | null | undefined): boolean {
  return typeof href === "string" && href.startsWith("https://");
}

const rate = (input: number, output: number, cacheRead?: number, cacheWrite?: number): ModelPrice => ({
  input,
  output,
  cacheRead,
  cacheWrite,
});

/** Static list rates, keyed by lowercase model id without a provider path prefix. */
export const STATIC_RATES: Readonly<Record<ProviderKind, Readonly<Record<string, ModelPrice>>>> = {
  gemini: {
    "gemini-4-carbon": rate(4, 20, 0.2),
    "gemini-4-neon": rate(3, 15, 0.15),
    "gemini-4-hydrogen": rate(1.5, 7.5, 0.075),
    "gemini-helium": rate(1.5, 7.5, 0.075),
    "gemini-4-helium": rate(1.5, 7.5, 0.075),
    "gemini-pro-orchestrator": rate(3, 15, 0.15),
    // Standard tier is discounted through 2026-12-31; 2027 list rates are 1.50 / 7.50 / 0.15.
    "gemini-3.8-flash": rate(0.75, 3.75, 0.075),
    "gemini-3.6-flash": rate(0.75, 3.75, 0.075),
    "gemini-3.5-flash-lite": rate(0.3, 2.5, 0.03),
    "gemini-3.1-flash-lite": rate(0.25, 1.5, 0.025),
    "gemini-3.1-pro-preview": rate(2, 12, 0.2),
    "gemini-3-flash-preview": rate(0.5, 3, 0.05),
  },
  meta: {
    // Meta Model API standard mode (per 1M tokens).
    "muse-wonder-1.0": rate(4, 20, 0.2),
    "muse-spark-1.3": rate(1.25, 4.25, 0.15),
    "muse-spark-1.2": rate(1.25, 4.25, 0.15),
    "muse-spark-1.1": rate(1.25, 4.25, 0.15),
    "muse-ember-1.1": rate(0.07, 0.35, 0.002),
    // Ember 1.0 has a higher long-context tier above 200K input tokens; the base tier is used here.
    "muse-ember-1.0": rate(0.1, 0.5, 0.004),
  },
  stencil: {
    // Stencil Cloud omp pass list prices (per 1M input / cached / output).
    "google/gemini-4-neon": rate(3, 15, 0.15, 3.75),
    "google/gemini-4-carbon": rate(4, 20, 0.2, 5),
    "google/gemini-4-hydrogen": rate(1.5, 7.5, 0.075, 1.875),
    "deepseek/deepseek-v4.1-flash": rate(0.15, 0.6, 0.003, 0),
    "anthropic/claude-opus-5-5": rate(4, 20, 0.2, 5),
    "anthropic/claude-fable-5-2": rate(8, 40, 0.2, 10),
    "anthropic/claude-sonnet-5-5": rate(2, 10, 0.1, 2.5),
    "anthropic/claude-haiku-5-5": rate(0.1, 0.5, 0.01, 0.125),
    "openai/gpt-6.3-astra": rate(8, 40, 0.4, 10),
    "openai/gpt-6.2-astra": rate(8, 40, 0.4, 10),
    "openai/gpt-6-astra": rate(10, 50, 1, 12.5),
    "openai/gpt-6.2-sol": rate(2, 10, 0.1, 2.5),
    "openai/gpt-6.1-terra": rate(1, 5, 0.05, 1.25),
    "openai/gpt-6-luna": rate(0.1, 0.5, 0.01, 0.125),
    "meta/muse-glimmer-1.5": rate(0, 0, 0, 0),
  },
  fireworks: {
    // Fireworks reference list rates per 1M input / cached / output. Nexus is a monthly
    // subscription plan; direct open-model IDs require Enterprise.
    "deepseek-v4p1-flash-1214": rate(0.15, 0.6, 0.003),
    "deepseek-v4p1-flash-1214-flex": rate(0.075, 0.6, 0),
    "deepseek-v4p1-flash-1214-ultrafast": rate(0.375, 1.5, 0.0075),
    "deepseek-v4p1-flash-1214-us": rate(0.1875, 0.75, 0.00375),
    "deepseek-v4p1-flash-1017": rate(0.3, 1.2, 0.006),
    "deepseek-v4p1-flash-1017-ultrafast": rate(1.2, 4.8, 0.024),
    "deepseek-v4p1-flash-1017-us": rate(0.45, 1.8, 0.009),
    "deepseek-v4p1-flash-us": rate(0.45, 1.8, 0.009),
    "deepseek-v4p1-flash-1017-flex": rate(0.15, 0.6, 0.003),
    "kimi-k3p1-pro": rate(2, 10, 0.2),
    "kimi-k3p1-pro-ultrafast": rate(5, 25, 0.5),
    "kimi-k3p1-pro-spot": rate(1, 5, 0.1),
    "kimi-k3p1-pro-us": rate(2.5, 12.5, 0.25),
    "kimi-k3": rate(3, 15, 0.3),
    "kimi-k3-fast": rate(4.5, 22.5, 0.45),
    "kimi-k3-us": rate(4.5, 22.5, 0.45),
    "glm-5p3": rate(1.4, 4.4, 0.26),
    "glm-5p3-fast": rate(2.1, 6.6, 0.39),
    "glm-5p3-us": rate(2.1, 6.6, 0.39),
    "glm-5p3-flex": rate(0.7, 2.2, 0.13),
    "glm-5p3-spot": rate(0.7, 2.2, 0.13),
    "glm-5p3-flash": rate(0.15, 0.5, 0.03),
    "glm-5p3-flash-flex": rate(0.075, 0.25, 0.015),
    "glm-5p3-flash-spot": rate(0.075, 0.25, 0.015),
    "glm-5p3-flash-us": rate(0.225, 0.75, 0.045),
    "minimax-m4": rate(0.8, 3.1, 0.05),
    "minimax-m4-1209": rate(0.8, 3.1, 0.05),
    "minimax-m3": rate(0.3, 1.2, 0.06),
    "minimax-m3p1-flash": rate(0.15, 0.6, 0.015),
    "qwen4-max": rate(1.5, 4.5, 0.075),
    "qwen4-max-spot": rate(0.75, 2.25, 0.0375),
    "gpt-oss-120b": rate(0.15, 0.6, 0.015),
    "ember-1": rate(3, 15, 0.3),
    // Configured aliases resolve to the upstream model rates above.
    "deepseek-v4p1-flash": rate(0.3, 1.2, 0.006),
    "deepseek-flash-latest": rate(0.3, 1.2, 0.006),
    "deepseek-v4p1-flash-flex": rate(0.075, 0.6, 0),
    "deepseek-v4p1-flash-ultrafast": rate(0.375, 1.5, 0.0075),
  },
  opengateway: {
    // OpenGateway list prices fallback when discovery metadata is unavailable.
    "deepseek-v4.1-flash-ultrafast": rate(0.3, 1.2, 0.006),
    "deepseek-v4.1-flash-eco": rate(0.3, 1.2, 0.006),
    "deepseek-v4-pro": rate(1.32, 3.96, 0.044),
    "deepseek-v4-flash": rate(0.44, 1.32, 0.014),
    "deepseek-flash": rate(0.15, 0.6, 0.003),
  },
  openrouter: {
    // OpenRouter publishes per-model list prices; these cover the common DeepSeek routes.
    "deepseek-v4.1-flash-1214": rate(0.15, 0.6, 0.003),
    "deepseek-v4.1-flash": rate(0.15, 0.6, 0.003),
    "deepseek-v4-pro": rate(1.32, 3.96, 0.044),
    "deepseek-v4-flash": rate(0.44, 1.32, 0.014),
    "deepseek-flash": rate(0.15, 0.6, 0.003),
  },
  claude: {
    // Anthropic API list prices (per 1M tokens), used for API-equivalent estimates of
    // subscription usage. Cache write defaults to 1.25x input except where published.
    "claude-opus-5-6": rate(4, 20, 0.2, 5),
    "claude-opus-5-5": rate(4, 20, 0.2, 5),
    "claude-sonnet-5-5": rate(2, 10, 0.2, 2.5),
    "claude-haiku-5-5": rate(0.1, 0.5, 0.01, 0.125),
    "claude-fable-5-2": rate(10, 50, 1, 12.5),
    "claude-fable-5-1": rate(10, 50, 0.25, 12.5),
    "claude-fable-5": rate(10, 50, 1, 12.5),
    "claude-opus-5": rate(5, 25, 0.5, 6.25),
    "claude-sonnet-5": rate(2, 10, 0.2, 2.5),
  },
  // agy resolves through the gemini and claude tables after stripping its prefix.
  agy: {},
  vercel: {
    // Common Vercel AI Gateway models; live discovery prices override these.
    "anthropic/claude-opus-5.5": rate(4, 20, 0.2, 5),
    "anthropic/claude-sonnet-5.5": rate(2, 10, 0.1, 2.5),
    "anthropic/claude-haiku-5.5": rate(0.1, 0.5, 0.01, 0.125),
    "openai/gpt-6.1-sol": rate(2, 10, 0.1, 2.5),
    "openai/gpt-6-sol": rate(2, 10, 0.2, 2.5),
    "google/gemini-4-argon": rate(4, 20, 0.2),
    "google/gemini-4-carbon": rate(4, 20, 0.2),
    "google/gemini-4-neon": rate(3, 15, 0.15),
    "google/gemini-4-hydrogen": rate(1.5, 7.5, 0.075),
    "deepseek/deepseek-v4.1-flash-1214": rate(0.25, 1, 0.005),
    "deepseek/deepseek-v4-pro": rate(1.32, 3.96, 0.132),
    "alibaba/qwen4-max": rate(1.5, 4.5, 0.075, 1.875),
    "minimax/minimax-m4": rate(0.8, 3.1, 0.05),
    "minimax/minimax-m3.1-flash": rate(0.15, 0.6, 0.015),
    "moonshotai/kimi-k3.1-pro": rate(2, 10, 0.2),
    "moonshotai/kimi-k3": rate(3, 15, 0.3),
    "zai/glm-5.3": rate(1.4, 4.4, 0.14),
    "zai/glm-5.3-flash": rate(0.15, 0.5, 0.03),
  },
};

function stripModelDecorations(model: string): string {
  return model
    .trim()
    .toLowerCase()
    .replace(/\([^)]*\)$/, "")
    .replace(/-\d{8}$/, "")
    .replace(/-\d{4}-\d{2}-\d{2}$/, "");
}

const EFFORT_SUFFIX = /-(low|medium|high|xhigh|max|minimal|thinking)$/;

function stripPrefix(key: string, prefixes: ReadonlyArray<string>): string {
  for (const prefix of prefixes) {
    if (key.startsWith(prefix)) return key.slice(prefix.length);
  }
  return key;
}

function fireworksKey(model: string): string {
  let key = model.trim().toLowerCase();
  if (key.startsWith("accounts/fireworks/models/")) key = key.slice("accounts/fireworks/models/".length);
  else if (key.startsWith("accounts/fireworks/routers/")) key = key.slice("accounts/fireworks/routers/".length);
  if (key.startsWith("fireworks/")) key = key.slice("fireworks/".length);
  return key.replace(/\./g, "p");
}

function rateLookup(kind: ProviderKind, model: string): ModelPrice | undefined {
  const table = STATIC_RATES[kind];
  const cleaned = stripModelDecorations(model);
  if (kind === "fireworks") {
    return table[fireworksKey(cleaned)];
  }
  if (kind === "stencil") {
    let key = stripPrefix(cleaned, ["stencil/"]);
    key = key.replace(EFFORT_SUFFIX, "");
    return table[key] ?? table[stripPrefix(key, ["openai/", "anthropic/", "google/"])];
  }
  if (kind === "claude") {
    let key = stripPrefix(cleaned, ["anthropic/", "claude/", "agy/"]);
    key = key.replace(EFFORT_SUFFIX, "").replace(/\./g, "-");
    return table[key];
  }
  if (kind === "agy") {
    let key = stripPrefix(cleaned, ["agy/"]);
    if (key.startsWith("claude")) {
      key = stripPrefix(key, ["anthropic/", "claude/"]).replace(EFFORT_SUFFIX, "").replace(/\./g, "-");
      return STATIC_RATES.claude[key];
    }
    key = stripPrefix(key, ["gemini-ultra-omp/", "gemini/", "google/"]).replace(EFFORT_SUFFIX, "");
    return STATIC_RATES.gemini[key] ?? STATIC_RATES.gemini[key.replace(/-latest$/, "-preview")];
  }
  if (kind === "gemini") {
    let key = stripPrefix(cleaned, ["gemini-ultra-omp/", "gemini/", "google/", "agy/"]);
    key = key.replace(EFFORT_SUFFIX, "");
    return table[key] ?? table[key.replace(/-latest$/, "-preview")];
  }
  if (kind === "vercel") {
    let key = cleaned;
    if (key.startsWith("vercel/")) key = key.slice("vercel/".length);
    if (table[key]) return table[key];
    const slash = key.indexOf("/");
    return slash > 0 ? table[key.slice(slash + 1)] : undefined;
  }
  if (kind === "opengateway" || kind === "openrouter") {
    // Provider route suffixes (:nitro, :floor, :online, :free) do not change list price.
    const base = cleaned.replace(/:(nitro|floor|online|free|extended)$/, "");
    const slash = base.indexOf("/");
    const bare = slash > 0 ? base.slice(slash + 1) : base;
    return table[base] ?? table[bare];
  }
  // Meta: contributor variants share the standard model's rate.
  return table[cleaned] ?? table[cleaned.replace(/-contributor$/, "")];
}

function cleanNumber(value: unknown): number {
  const n = typeof value === "number" ? value : Number(value ?? 0);
  return Number.isFinite(n) && n > 0 ? n : 0;
}

function hasInfinite(value: unknown): boolean {
  return typeof value === "number" && !Number.isFinite(value) && !Number.isNaN(value);
}

function overridePrice(pricing: UsageModel["pricing"]): ModelPrice | undefined {
  if (!pricing) return undefined;
  const input = typeof pricing.input === "number" && Number.isFinite(pricing.input) && pricing.input >= 0 ? pricing.input : undefined;
  const output = typeof pricing.output === "number" && Number.isFinite(pricing.output) && pricing.output >= 0 ? pricing.output : undefined;
  if (input === undefined && output === undefined) return undefined;
  return {
    input: input ?? 0,
    output: output ?? 0,
    cacheRead:
      typeof pricing.cache_read === "number" && Number.isFinite(pricing.cache_read) && pricing.cache_read >= 0 ? pricing.cache_read : undefined,
    cacheWrite:
      typeof pricing.cache_write === "number" && Number.isFinite(pricing.cache_write) && pricing.cache_write >= 0 ? pricing.cache_write : undefined,
  };
}

export function findModelRate(kind: ProviderKind, model: string, override?: UsageModel["pricing"]): ModelPrice | undefined {
  return overridePrice(override) ?? rateLookup(kind, model);
}

function costOf(price: ModelPrice, input: number, output: number, cacheRead: number, cacheWrite: number): number {
  const cacheReadRate = price.cacheRead ?? price.input;
  const cacheWriteRate = price.cacheWrite ?? price.input;
  return (input * price.input + output * price.output + cacheRead * cacheReadRate + cacheWrite * cacheWriteRate) / 1_000_000;
}

/**
 * Prompt-input cost saved by caching relative to billing every prompt token uncached:
 * uncached prompt cost minus (input + cache read + cache write) at their actual rates.
 * Negative when cache writes cost more than cache reads save (same as OMP's cacheSaved).
 */
function cacheSavedOf(price: ModelPrice, input: number, cacheRead: number, cacheWrite: number): number {
  const cacheReadRate = price.cacheRead ?? price.input;
  const cacheWriteRate = price.cacheWrite ?? price.input;
  const uncached = (input + cacheRead + cacheWrite) * price.input;
  const cached = input * price.input + cacheRead * cacheReadRate + cacheWrite * cacheWriteRate;
  return (uncached - cached) / 1_000_000;
}

export type CostEstimate =
  | { readonly status: "ok"; readonly usd: number; readonly cacheSaved?: number; readonly partial?: boolean }
  | { readonly status: "zero"; readonly usd: 0; readonly cacheSaved?: 0; readonly partial?: boolean }
  | { readonly status: "unavailable"; readonly usd: null; readonly cacheSaved?: null };

/**
 * Estimate USD spend for one credential's usage from its per-model totals.
 * Returns zero for no usage or zero tokens, and unavailable when usage cannot be priced
 * (no model breakdown, an unknown model, missing rate, or uncovered totals).
 */
export function estimateUsageCost(usage: UsageForCost | null | undefined, provider: string | null | undefined): CostEstimate {
  if (!usage) return { status: "zero", usd: 0, cacheSaved: 0 };
  const kind = providerKind(provider);
  if (
    hasInfinite(usage.requests) ||
    hasInfinite(usage.input_tokens) ||
    hasInfinite(usage.output_tokens) ||
    hasInfinite(usage.cache_read_tokens) ||
    hasInfinite(usage.cache_write_tokens)
  ) {
    return { status: "unavailable", usd: null, cacheSaved: null };
  }
  const totalInput = cleanNumber(usage.input_tokens);
  const totalOutput = cleanNumber(usage.output_tokens);
  const totalCacheRead = cleanNumber(usage.cache_read_tokens);
  const totalCacheWrite = cleanNumber(usage.cache_write_tokens);
  const totalTokens = totalInput + totalOutput + totalCacheRead + totalCacheWrite;
  const totalRequests = cleanNumber(usage.requests);
  if (totalTokens === 0 && totalRequests === 0) return { status: "zero", usd: 0, cacheSaved: 0 };
  // Requests that consumed no tokens cost nothing regardless of model pricing.
  if (totalTokens === 0) return { status: "zero", usd: 0, cacheSaved: 0 };
  if (!kind) return { status: "unavailable", usd: null, cacheSaved: null };

  const models = usage.models ?? [];
  if (models.length === 0) return { status: "unavailable", usd: null, cacheSaved: null };

  let cost = 0;
  let cacheSaved = 0;
  let pricedTokens = 0;
  let pricedRequests = 0;
  for (const entry of models) {
    if (
      hasInfinite(entry.requests) ||
      hasInfinite(entry.input_tokens) ||
      hasInfinite(entry.output_tokens) ||
      hasInfinite(entry.cache_read_tokens) ||
      hasInfinite(entry.cache_write_tokens)
    ) {
      return { status: "unavailable", usd: null, cacheSaved: null };
    }
    const input = cleanNumber(entry.input_tokens);
    const output = cleanNumber(entry.output_tokens);
    const cacheRead = cleanNumber(entry.cache_read_tokens);
    const cacheWrite = cleanNumber(entry.cache_write_tokens);
    const tokens = input + output + cacheRead + cacheWrite;
    if (tokens === 0) continue;
    const price = findModelRate(kind, entry.model ?? "", entry.pricing);
    if (!price) return { status: "unavailable", usd: null, cacheSaved: null };
    const amount = costOf(price, input, output, cacheRead, cacheWrite);
    const saved = cacheSavedOf(price, input, cacheRead, cacheWrite);
    if (!Number.isFinite(amount) || !Number.isFinite(saved)) {
      return { status: "unavailable", usd: null, cacheSaved: null };
    }
    cost += amount;
    cacheSaved += saved;
    pricedTokens += tokens;
  }

  // Totals that the model breakdown does not cover (e.g. events recorded without a model)
  // cannot be priced, so the estimate is unavailable rather than understated.
  if (pricedTokens < totalTokens) return { status: "unavailable", usd: null, cacheSaved: null };
  if (!Number.isFinite(cost) || cost < 0) return { status: "unavailable", usd: null, cacheSaved: null };
  if (cost === 0) return { status: "zero", usd: 0, cacheSaved: 0 };
  return { status: "ok", usd: cost, cacheSaved };
}

/**
 * Estimate API-equivalent cost for a subscription account whose usage includes legacy
 * rows without a model name (imported totals). Priced model rows are summed; unattributed
 * or uncovered tokens mark the result `partial` instead of discarding the whole estimate.
 * Unknown non-empty models still fail closed.
 */
export function estimateAccountCost(usage: UsageForCost | null | undefined, provider: string | null | undefined): CostEstimate {
  if (!usage) return { status: "zero", usd: 0, cacheSaved: 0 };
  const kind = providerKind(provider);
  if (
    hasInfinite(usage.requests) ||
    hasInfinite(usage.input_tokens) ||
    hasInfinite(usage.output_tokens) ||
    hasInfinite(usage.cache_read_tokens) ||
    hasInfinite(usage.cache_write_tokens)
  ) {
    return { status: "unavailable", usd: null, cacheSaved: null };
  }
  const totalInput = cleanNumber(usage.input_tokens);
  const totalOutput = cleanNumber(usage.output_tokens);
  const totalCacheRead = cleanNumber(usage.cache_read_tokens);
  const totalCacheWrite = cleanNumber(usage.cache_write_tokens);
  const totalTokens = totalInput + totalOutput + totalCacheRead + totalCacheWrite;
  if (totalTokens === 0) return { status: "zero", usd: 0, cacheSaved: 0 };
  if (!kind) return { status: "unavailable", usd: null, cacheSaved: null };
  const models = usage.models ?? [];
  if (models.length === 0) return { status: "unavailable", usd: null, cacheSaved: null };

  let cost = 0;
  let cacheSaved = 0;
  let pricedTokens = 0;
  for (const entry of models) {
    if (
      hasInfinite(entry.requests) ||
      hasInfinite(entry.input_tokens) ||
      hasInfinite(entry.output_tokens) ||
      hasInfinite(entry.cache_read_tokens) ||
      hasInfinite(entry.cache_write_tokens)
    ) {
      return { status: "unavailable", usd: null, cacheSaved: null };
    }
    const input = cleanNumber(entry.input_tokens);
    const output = cleanNumber(entry.output_tokens);
    const cacheRead = cleanNumber(entry.cache_read_tokens);
    const cacheWrite = cleanNumber(entry.cache_write_tokens);
    const tokens = input + output + cacheRead + cacheWrite;
    if (tokens === 0) continue;
    // Legacy imported rows carry no model; leave them out of the priced sum.
    if (!(entry.model ?? "").trim()) continue;
    const price = findModelRate(kind, entry.model, entry.pricing);
    if (!price) return { status: "unavailable", usd: null, cacheSaved: null };
    const amount = costOf(price, input, output, cacheRead, cacheWrite);
    const saved = cacheSavedOf(price, input, cacheRead, cacheWrite);
    if (!Number.isFinite(amount) || !Number.isFinite(saved)) {
      return { status: "unavailable", usd: null, cacheSaved: null };
    }
    cost += amount;
    cacheSaved += saved;
    pricedTokens += tokens;
  }
  if (pricedTokens === 0) return { status: "unavailable", usd: null, cacheSaved: null };
  if (!Number.isFinite(cost) || cost < 0 || !Number.isFinite(cacheSaved)) {
    return { status: "unavailable", usd: null, cacheSaved: null };
  }
  const partial = pricedTokens < totalTokens;
  if (cost === 0) return { status: "zero", usd: 0, cacheSaved: 0, partial };
  return { status: "ok", usd: cost, cacheSaved, partial };
}

/** Format USD without scientific notation. Zero is $0.00; positive sub-cent is <$0.01. */
export function formatUSD(value: number): string {
  if (!Number.isFinite(value) || value < 0) return "—";
  if (value === 0) return "$0.00";
  if (value < 0.01) return "<$0.01";
  return new Intl.NumberFormat("en-US", {
    style: "currency",
    currency: "USD",
    minimumFractionDigits: 2,
    maximumFractionDigits: 2,
  }).format(value);
}

/** Display string for an estimate: currency, <$0.01, $0.00, or the unavailable fallback. */
export function formatEstimate(estimate: CostEstimate): string {
  return estimate.status === "unavailable" ? "Est. unavailable" : formatUSD(estimate.usd);
}

/** Display string for cache savings: unavailable is an em dash, negative/zero is $0.00. */
export function formatCacheSaved(estimate: CostEstimate): string {
  if (estimate.status === "unavailable") return "—";
  const saved = estimate.cacheSaved ?? 0;
  return saved > 0 ? formatUSD(saved) : "$0.00";
}

/** Sum several estimates; any unavailable entry makes the total unavailable. */
export function sumEstimates(estimates: ReadonlyArray<CostEstimate>): CostEstimate {
  let total = 0;
  let saved = 0;
  for (const estimate of estimates) {
    if (estimate.status === "unavailable") return { status: "unavailable", usd: null, cacheSaved: null };
    total += estimate.usd;
    saved += estimate.cacheSaved ?? 0;
  }
  if (!Number.isFinite(total) || total < 0 || !Number.isFinite(saved)) {
    return { status: "unavailable", usd: null, cacheSaved: null };
  }
  return total === 0 ? { status: "zero", usd: 0, cacheSaved: 0 } : { status: "ok", usd: total, cacheSaved: saved };
}

/** Standard subscription tiers offered as quick picks in the dashboard. */
export const PLAN_PRICE_PRESETS = [20, 100, 200] as const;

export type BillingRole = "subscription" | "api_key";

export type PlanPriceSource = "user" | "estimated" | "none";

export interface PlanPriceMeta {
  readonly provider?: string | null;
  readonly planName?: string | null;
  readonly planStatus?: string | null;
  readonly planExempt?: boolean | null;
  readonly healthDetail?: string | null;
}

export interface EstimatedPlanPrice {
  readonly monthlyUsd: number | null;
  readonly basis: string;
  readonly confidence: "inferred" | "provider_default" | "none";
}

export interface ResolvedPlanPrice {
  readonly monthlyUsd: number | null;
  readonly source: PlanPriceSource;
  readonly basis: string | null;
}

export interface PlanValue {
  readonly status: "ok" | "unconfigured" | "unavailable";
  readonly monthlyPriceUsd: number | null;
  readonly months: number;
  readonly planCostUsd: number | null;
  readonly apiEquivUsd: number | null;
  readonly uncachedApiUsd: number | null;
  readonly cacheSavedUsd: number | null;
  readonly netSavedUsd: number | null;
  readonly roiMultiple: number | null;
  readonly partial: boolean;
  readonly priceSource?: PlanPriceSource;
  readonly priceBasis?: string | null;
}

export interface SavingsEntry {
  readonly role: BillingRole;
  readonly estimate: CostEstimate;
  readonly monthlyPriceUsd?: number | null;
  readonly estimatedMonthlyPriceUsd?: number | null;
}

export interface SavingsBreakdown {
  readonly months: number;
  readonly totalApiEquivUsd: number;
  readonly planApiEquivUsd: number;
  readonly planUncachedApiEquivUsd: number;
  readonly planTotalApiEquivUsd: number;
  readonly planCostUsd: number;
  readonly comparablePlanCostUsd: number;
  readonly planNetSavedUsd: number | null;
  readonly planRoiMultiple: number | null;
  readonly planCacheSavedUsd: number;
  readonly configuredPlanCount: number;
  readonly estimatedPlanCount: number;
  readonly estimatedPlanCostUsd: number;
  readonly unconfiguredPlanCount: number;
  readonly comparablePlanCount: number;
  readonly unpricedPlanCount: number;
  readonly apiKeySpendUsd: number;
  readonly apiKeyCacheSavedUsd: number;
  readonly unpricedApiKeyCount: number;
  readonly totalCacheSavedUsd: number;
  readonly status: "ok" | "zero" | "unavailable";
  readonly partial: boolean;
}

const DAY_MS = 86_400_000;

/** Normalize a billing-month count: positive integers, defaulting to 1. */
function normalizeMonths(months: number | undefined): number {
  if (typeof months !== "number" || !Number.isFinite(months) || months < 1) return 1;
  return Math.floor(months);
}

/**
 * Whole 30-day billing cycles since tracking started, conservative (ceiling) with a
 * minimum of one month so the first month's fee is always counted. Invalid or future
 * timestamps fall back to one month.
 */
export function billingMonthsElapsed(startedAt: string | null | undefined, nowMs: number): number {
  if (typeof startedAt !== "string" || startedAt === "" || !Number.isFinite(nowMs)) return 1;
  const startedMs = Date.parse(startedAt);
  if (!Number.isFinite(startedMs) || startedMs >= nowMs) return 1;
  const days = (nowMs - startedMs) / DAY_MS;
  if (days <= 30) return 1;
  return Math.max(1, Math.ceil(days / 30));
}

function validMonthlyPrice(monthlyPriceUsd: number | null | undefined): number | null {
  if (typeof monthlyPriceUsd !== "number" || !Number.isFinite(monthlyPriceUsd) || monthlyPriceUsd < 0) return null;
  return monthlyPriceUsd;
}

type PlanEstimateRule = {
  readonly match: RegExp;
  readonly usd: number;
  readonly label: string;
};

const CLAUDE_TIER_RULES: ReadonlyArray<PlanEstimateRule> = [
  { match: /\bmax\s*20x\b|\b20x\b/, usd: 200, label: "Claude Max 20x" },
  { match: /\bmax\s*5x\b|\b5x\b|\bmax\b|\bpro\s+max\b/, usd: 100, label: "Claude Max 5x" },
  { match: /\bteam\b|\benterprise\b/, usd: 30, label: "Claude Team" },
  { match: /\bfree\b/, usd: 0, label: "Claude Free" },
  { match: /\bpro\b|\bplus\b|\bstandard\b|\bstarter\b/, usd: 20, label: "Claude Pro" },
];

const OPENAI_TIER_RULES: ReadonlyArray<PlanEstimateRule> = [
  { match: /\bpro\b/, usd: 200, label: "ChatGPT Pro" },
  { match: /\bteam\b|\benterprise\b|\bbusiness\b/, usd: 30, label: "ChatGPT Team" },
  { match: /\bfree\b/, usd: 0, label: "ChatGPT Free" },
  { match: /\bplus\b|\bpersonal\b|\bgo\b/, usd: 20, label: "ChatGPT Plus" },
];

// Official Google One AI plans (USD/mo, post-I/O 2026):
// Free $0, AI Plus $4.99 (~$5), AI Pro $19.99 (~$20),
// AI Ultra 5x $99.99 (~$100; CA$139.99), AI Ultra 20x $199.99 (~$200; CA$279.99, cut from $250).
const GOOGLE_TIER_RULES: ReadonlyArray<PlanEstimateRule> = [
  { match: /\bultra\s*(?:\(\s*)?20x\b|\b20x\s*ultra\b/, usd: 200, label: "Google AI Ultra 20x" },
  { match: /\bultra\s*(?:\(\s*)?5x\b|\b5x\s*ultra\b/, usd: 100, label: "Google AI Ultra 5x" },
  { match: /\bultra\b/, usd: 100, label: "Google AI Ultra" },
  { match: /\bfree\b/, usd: 0, label: "Google AI Free" },
  { match: /\bpro\b|\bai\s*pro\b/, usd: 20, label: "Google AI Pro" },
  { match: /\bplus\b|\bai\s*plus\b/, usd: 5, label: "Google AI Plus" },
];

const STENCIL_TIER_RULES: ReadonlyArray<PlanEstimateRule> = [
  { match: /\bmax\b/, usd: 200, label: "OMP Pass Max" },
  { match: /\bteam\b|\benterprise\b|\bpro\+/, usd: 100, label: "OMP Pass Team" },
  { match: /\bpro\b|\bplus\b|\bstandard\b/, usd: 20, label: "OMP Pass Pro" },
];

const FIREWORKS_TIER_RULES: ReadonlyArray<PlanEstimateRule> = [
  { match: /\bteam\b|\bbusiness\b/, usd: 10, label: "Fireworks Nexus Team" },
  { match: /\bpro\b|\bplus\b/, usd: 8, label: "Fireworks Nexus Pro" },
];

const KIMI_TIER_RULES: ReadonlyArray<PlanEstimateRule> = [
  { match: /\bmax\b|\bpro\b/, usd: 100, label: "Kimi Max" },
  { match: /\bfree\b/, usd: 0, label: "Kimi Free" },
  { match: /\bplus\b|\bstandard\b|\bgo\b|\bmoonshot\b/, usd: 20, label: "Kimi Pro" },
];

const PAY_PER_USE_PROVIDERS: Readonly<Record<string, true>> = {
  gemini: true,
  "google-ai-api": true,
  "google-ai-studio": true,
  "gemini-api": true,
  "gemini-apikey": true,
  meta: true,
  vercel: true,
  openrouter: true,
  "openai-compatibility": true,
  "claude-api": true,
  "anthropic-api": true,
  "fireworks-serverless": true,
  "fireworks-api": true,
};

const MAX_PLAN_TEXT = 128;

const boundedPlanText = (value: string | null | undefined): string => {
  if (typeof value !== "string") return "";
  const trimmed = value.trim();
  return trimmed.length > MAX_PLAN_TEXT ? trimmed.slice(0, MAX_PLAN_TEXT) : trimmed;
};

const matchTier = (rules: ReadonlyArray<PlanEstimateRule>, text: string): PlanEstimateRule | undefined =>
  rules.find((rule) => rule.match.test(text));

/**
 * Rough monthly fee estimate for a subscription credential, inferred from the provider and
 * plan label/tier/status the hub already knows. Returns monthlyUsd null when the provider is
 * not a known subscription (e.g. pay-per-use API keys) or no tier can be inferred; the
 * result is explicitly labelled as an estimate in `basis`.
 */
export function estimatePlanPrice(meta: PlanPriceMeta): EstimatedPlanPrice {
  const provider = boundedPlanText(meta.provider).toLowerCase();
  const planName = boundedPlanText(meta.planName).toLowerCase();
  const planStatus = boundedPlanText(meta.planStatus).toLowerCase();
  const healthDetail = boundedPlanText(meta.healthDetail);
  if (!provider) return { monthlyUsd: null, basis: "", confidence: "none" };
  if (PAY_PER_USE_PROVIDERS[provider] || /(?:^|-)(?:api|apikey|api-key|serverless|compatibility)(?:$|-)/.test(provider)) {
    return { monthlyUsd: null, basis: "", confidence: "none" };
  }

  const combined = `${planName} ${planStatus}`.trim();
  const healthPlan = /^plan:\s*(.+)$/i.exec(healthDetail)?.[1]?.toLowerCase() ?? "";

  if (provider === "stencil" || provider === "omp" || provider.startsWith("omp-") || provider.includes("omp pass")) {
    if (meta.planExempt === true || planStatus === "exempt" || planStatus === "free") {
      return { monthlyUsd: 0, basis: "OMP Pass exempt/free tier est.", confidence: "inferred" };
    }
    const tier = matchTier(STENCIL_TIER_RULES, combined);
    if (tier) return { monthlyUsd: tier.usd, basis: `${tier.label} est.`, confidence: "inferred" };
    return { monthlyUsd: 20, basis: "OMP Pass base tier est.", confidence: "provider_default" };
  }
  if (provider.includes("fireworks") || provider.includes("nexus")) {
    // Official Nexus plans: Pro = $8/mo, Team = $10/seat/mo, Enterprise = usage-based.
    if (/enterprise/.test(combined)) return { monthlyUsd: null, basis: "", confidence: "none" };
    const tier = matchTier(FIREWORKS_TIER_RULES, combined);
    if (tier) return { monthlyUsd: tier.usd, basis: `${tier.label} est.`, confidence: "inferred" };
    return { monthlyUsd: 8, basis: "Fireworks Nexus Pro default est.", confidence: "provider_default" };
  }
  if (provider.includes("claude") || provider.includes("anthropic")) {
    const tier = matchTier(CLAUDE_TIER_RULES, combined);
    if (tier) return { monthlyUsd: tier.usd, basis: `${tier.label} est.`, confidence: "inferred" };
    return { monthlyUsd: 20, basis: "Claude plan default est.", confidence: "provider_default" };
  }
  if (provider.includes("codex") || provider.includes("chatgpt") || provider.includes("openai")) {
    const tier = matchTier(OPENAI_TIER_RULES, combined);
    if (tier) return { monthlyUsd: tier.usd, basis: `${tier.label} est.`, confidence: "inferred" };
    return { monthlyUsd: 20, basis: "ChatGPT plan default est.", confidence: "provider_default" };
  }
  if (provider.includes("google") || provider.includes("gemini") || provider.includes("agy") || provider.includes("antigravity")) {
    if (provider === "gemini" || provider === "google-ai-api") {
      return { monthlyUsd: null, basis: "", confidence: "none" };
    }
    const tier = matchTier(GOOGLE_TIER_RULES, combined) ?? (healthPlan ? matchTier(GOOGLE_TIER_RULES, healthPlan) : undefined);
    if (tier) return { monthlyUsd: tier.usd, basis: `${tier.label} est.`, confidence: "inferred" };
    if (provider === "google-ai-ultra") {
      return { monthlyUsd: 100, basis: "Google AI Ultra default est.", confidence: "provider_default" };
    }
    return { monthlyUsd: 20, basis: "Google AI plan default est.", confidence: "provider_default" };
  }
  if (provider.includes("kimi") || provider.includes("moonshot")) {
    const tier = matchTier(KIMI_TIER_RULES, combined);
    if (tier) return { monthlyUsd: tier.usd, basis: `${tier.label} est.`, confidence: "inferred" };
    return { monthlyUsd: 20, basis: "Kimi plan default est.", confidence: "provider_default" };
  }
  return { monthlyUsd: null, basis: "", confidence: "none" };
}

/**
 * Resolve the monthly plan fee to display: an explicit user-configured price (including $0)
 * always wins; otherwise fall back to the rough tier estimate when available.
 */
export function resolvePlanPrice(
  userPriceUsd: number | null | undefined,
  meta?: PlanPriceMeta,
): ResolvedPlanPrice {
  const userPrice = validMonthlyPrice(userPriceUsd);
  if (userPrice !== null) return { monthlyUsd: userPrice, source: "user", basis: null };
  if (!meta) return { monthlyUsd: null, source: "none", basis: null };
  const estimate = estimatePlanPrice(meta);
  if (estimate.monthlyUsd === null) return { monthlyUsd: null, source: "none", basis: null };
  return { monthlyUsd: estimate.monthlyUsd, source: "estimated", basis: estimate.basis };
}

/**
 * Compare a subscription's monthly fee against the API-equivalent list cost of its usage.
 * `netSavedUsd = apiEquivUsd - planCostUsd`; cache savings are already inside apiEquivUsd
 * and are never added again.
 */
export function computePlanValue(
  estimate: CostEstimate,
  monthlyPriceUsd: number | null | undefined,
  months?: number,
  options?: { readonly estimatedMonthlyPriceUsd?: number | null; readonly priceBasis?: string | null },
): PlanValue {
  const count = normalizeMonths(months);
  const userPrice = validMonthlyPrice(monthlyPriceUsd);
  const estimatedPrice = validMonthlyPrice(options?.estimatedMonthlyPriceUsd);
  const price = userPrice !== null ? userPrice : estimatedPrice;
  const priceSource: PlanPriceSource = userPrice !== null ? "user" : estimatedPrice !== null ? "estimated" : "none";
  const priceBasis = priceSource === "estimated" ? (options?.priceBasis ?? "estimated") : null;
  const apiEquivUsd = estimate.status !== "unavailable" && Number.isFinite(estimate.usd) ? estimate.usd : null;
  const cacheSavedUsd =
    estimate.status !== "unavailable" && Number.isFinite(estimate.cacheSaved ?? 0) ? (estimate.cacheSaved ?? 0) : null;
  const priced = apiEquivUsd !== null && cacheSavedUsd !== null;
  const uncachedApiUsd = apiEquivUsd !== null && cacheSavedUsd !== null ? apiEquivUsd + cacheSavedUsd : null;
  const planCostUsd = price !== null ? price * count : null;
  const partial = estimate.status !== "unavailable" && estimate.partial === true;

  if (price === null) {
    return {
      status: "unconfigured",
      monthlyPriceUsd: null,
      months: count,
      planCostUsd: null,
      apiEquivUsd,
      uncachedApiUsd,
      cacheSavedUsd,
      netSavedUsd: null,
      roiMultiple: null,
      partial,
      priceSource,
      priceBasis,
    };
  }
  if (!priced || apiEquivUsd === null || planCostUsd === null) {
    return {
      status: "unavailable",
      monthlyPriceUsd: price,
      months: count,
      planCostUsd,
      apiEquivUsd: null,
      uncachedApiUsd: null,
      cacheSavedUsd: null,
      netSavedUsd: null,
      roiMultiple: null,
      partial,
      priceSource,
      priceBasis,
    };
  }
  return {
    status: "ok",
    monthlyPriceUsd: price,
    months: count,
    planCostUsd,
    apiEquivUsd,
    uncachedApiUsd,
    cacheSavedUsd,
    netSavedUsd: apiEquivUsd - planCostUsd,
    roiMultiple: planCostUsd > 0 ? apiEquivUsd / planCostUsd : null,
    partial,
    priceSource,
    priceBasis,
  };
}

/** Format a signed USD amount: +$450.00, -$90.00, $0.00, +<$0.01, or — for non-finite input. */
export function formatSignedUSD(value: number): string {
  if (!Number.isFinite(value)) return "—";
  if (value === 0) return "$0.00";
  const sign = value > 0 ? "+" : "-";
  const abs = Math.abs(value);
  if (abs < 0.01) return `${sign}<$0.01`;
  const formatted = new Intl.NumberFormat("en-US", {
    style: "currency",
    currency: "USD",
    minimumFractionDigits: 2,
    maximumFractionDigits: 2,
  }).format(abs);
  return sign + formatted;
}

/**
 * Aggregate savings across subscriptions and API keys without double counting caching.
 * Subscription cash savings = comparable API-equivalent usage minus comparable plan fees;
 * unconfigured prices or unpriced models never fabricate a savings/loss number.
 */
export function summarizeSavings(
  entries: ReadonlyArray<SavingsEntry>,
  options?: { readonly months?: number },
): SavingsBreakdown {
  const months = normalizeMonths(options?.months);
  let planApiEquivUsd = 0;
  let planUncachedApiEquivUsd = 0;
  let planTotalApiEquivUsd = 0;
  let planCostUsd = 0;
  let comparablePlanCostUsd = 0;
  let estimatedPlanCostUsd = 0;
  let planCacheSavedUsd = 0;
  let allPlanCacheSavedUsd = 0;
  let configuredPlanCount = 0;
  let estimatedPlanCount = 0;
  let unconfiguredPlanCount = 0;
  let comparablePlanCount = 0;
  let unpricedPlanCount = 0;
  let apiKeySpendUsd = 0;
  let apiKeyCacheSavedUsd = 0;
  let unpricedApiKeyCount = 0;
  let pricedCount = 0;
  let partial = false;

  for (const entry of entries) {
    const estimate = entry.estimate;
    const priced = estimate.status !== "unavailable" && Number.isFinite(estimate.usd) && Number.isFinite(estimate.cacheSaved ?? 0);

    if (entry.role === "api_key") {
      if (!priced) {
        unpricedApiKeyCount++;
        partial = true;
        continue;
      }
      pricedCount++;
      apiKeySpendUsd += estimate.usd;
      apiKeyCacheSavedUsd += estimate.cacheSaved ?? 0;
      if (estimate.partial === true) partial = true;
      continue;
    }

    const userPrice = validMonthlyPrice(entry.monthlyPriceUsd);
    const estimatedPrice = validMonthlyPrice(entry.estimatedMonthlyPriceUsd);
    const price = userPrice !== null ? userPrice : estimatedPrice;
    if (userPrice !== null) {
      configuredPlanCount++;
      planCostUsd += userPrice * months;
    } else if (estimatedPrice !== null) {
      estimatedPlanCount++;
      planCostUsd += estimatedPrice * months;
      estimatedPlanCostUsd += estimatedPrice * months;
      partial = true;
    } else {
      unconfiguredPlanCount++;
      partial = true;
    }
    if (!priced) {
      unpricedPlanCount++;
      partial = true;
      continue;
    }
    const cacheSaved = estimate.cacheSaved ?? 0;
    pricedCount++;
    planTotalApiEquivUsd += estimate.usd;
    allPlanCacheSavedUsd += cacheSaved;
    if (price !== null) {
      comparablePlanCount++;
      planApiEquivUsd += estimate.usd;
      comparablePlanCostUsd += price * months;
      planUncachedApiEquivUsd += estimate.usd + cacheSaved;
      planCacheSavedUsd += cacheSaved;
    }
    if (estimate.partial === true) partial = true;
  }

  const totalApiEquivUsd = planTotalApiEquivUsd + apiKeySpendUsd;
  const reportedPlanCacheSavedUsd = comparablePlanCount > 0 ? planCacheSavedUsd : allPlanCacheSavedUsd;
  const totalCacheSavedUsd = reportedPlanCacheSavedUsd + apiKeyCacheSavedUsd;
  let status: "ok" | "zero" | "unavailable";
  if (entries.length === 0) status = "zero";
  else if (pricedCount === 0) status = "unavailable";
  else status = "ok";

  const planNetSavedUsd =
    comparablePlanCount > 0 && status !== "unavailable" ? planApiEquivUsd - comparablePlanCostUsd : null;
  const planRoiMultiple =
    comparablePlanCostUsd > 0 && comparablePlanCount > 0 && status !== "unavailable"
      ? planApiEquivUsd / comparablePlanCostUsd
      : null;

  return {
    months,
    totalApiEquivUsd,
    planApiEquivUsd,
    planUncachedApiEquivUsd,
    planTotalApiEquivUsd,
    planCostUsd,
    comparablePlanCostUsd,
    planNetSavedUsd,
    planRoiMultiple,
    planCacheSavedUsd: reportedPlanCacheSavedUsd,
    configuredPlanCount,
    estimatedPlanCount,
    estimatedPlanCostUsd,
    unconfiguredPlanCount,
    comparablePlanCount,
    unpricedPlanCount,
    apiKeySpendUsd,
    apiKeyCacheSavedUsd,
    unpricedApiKeyCount,
    totalCacheSavedUsd,
    status,
    partial,
  };
}

export interface EstimateSummary {
  readonly usd: number;
  readonly cacheSaved: number;
  readonly pricedCount: number;
  readonly unpricedCount: number;
  readonly status: "ok" | "zero" | "unavailable";
  readonly partial: boolean;
}

/**
 * Aggregate estimates across mixed priced/unpriced credentials without collapsing the total
 * when one provider has no list prices. `partial` marks totals that omit unpriced entries.
 */
export function summarizeEstimates(estimates: ReadonlyArray<CostEstimate>): EstimateSummary {
  let usd = 0;
  let cacheSaved = 0;
  let pricedCount = 0;
  let unpricedCount = 0;
  for (const estimate of estimates) {
    if (estimate.status === "unavailable") {
      unpricedCount++;
      continue;
    }
    pricedCount++;
    usd += estimate.usd;
    cacheSaved += estimate.cacheSaved ?? 0;
  }
  if (!Number.isFinite(usd) || !Number.isFinite(cacheSaved) || usd < 0) {
    return { usd: 0, cacheSaved: 0, pricedCount: 0, unpricedCount: estimates.length, status: "unavailable", partial: false };
  }
  if (pricedCount === 0) {
    return {
      usd: 0,
      cacheSaved: 0,
      pricedCount: 0,
      unpricedCount,
      status: unpricedCount > 0 ? "unavailable" : "zero",
      partial: false,
    };
  }
  return {
    usd,
    cacheSaved,
    pricedCount,
    unpricedCount,
    status: usd === 0 ? "zero" : "ok",
    partial: unpricedCount > 0 || estimates.some((estimate) => estimate.status !== "unavailable" && estimate.partial === true),
  };
}
