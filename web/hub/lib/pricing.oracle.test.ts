import { test } from "node:test";
import assert from "node:assert/strict";
import * as pricing from "./pricing";
import {
  estimateUsageCost,
  findModelRate,
  formatEstimate,
  formatUSD,
  isHttpsUrl,
  PROVIDER_LINKS,
  providerKind,
  providerLinks,
  sumEstimates,
  type CostEstimate,
  type UsageForCost,
} from "./pricing";

type CostEstimateWithCache = CostEstimate & { readonly cacheSaved?: number | null };

interface EstimateSummaryShape {
  readonly usd: number;
  readonly cacheSaved: number;
  readonly pricedCount: number;
  readonly unpricedCount: number;
  readonly status: "ok" | "zero" | "unavailable";
  readonly partial: boolean;
}

const getFormatCacheSaved = (): ((estimate: CostEstimate) => string) => {
  const fn = (pricing as Record<string, unknown>).formatCacheSaved;
  assert.equal(typeof fn, "function", "pricing.ts must export formatCacheSaved(estimate)");
  return fn as (estimate: CostEstimate) => string;
};

const getSummarizeEstimates = (): ((estimates: ReadonlyArray<CostEstimate>) => EstimateSummaryShape) => {
  const fn = (pricing as Record<string, unknown>).summarizeEstimates;
  assert.equal(typeof fn, "function", "pricing.ts must export summarizeEstimates(estimates)");
  return fn as (estimates: ReadonlyArray<CostEstimate>) => EstimateSummaryShape;
};

const usage = (over: Partial<UsageForCost>): UsageForCost => ({
  requests: 0,
  input_tokens: 0,
  output_tokens: 0,
  cache_read_tokens: 0,
  cache_write_tokens: 0,
  models: [],
  ...over,
});

const approxEqual = (actual: number | null | undefined, expected: number, label: string) => {
  assert.equal(typeof actual, "number", `${label}: expected number, got ${String(actual)}`);
  assert.ok(Math.abs((actual as number) - expected) < 1e-9, `${label}: expected ${expected}, got ${actual}`);
};

test("oracle: providerKind supports subscription account providers and preserves existing ones", () => {
  assert.equal(providerKind("claude"), "claude");
  assert.equal(providerKind("Claude"), "claude");
  assert.equal(providerKind("anthropic"), "claude");
  assert.equal(providerKind("agy"), "agy");
  assert.equal(providerKind("agy-host"), "agy");
  assert.equal(providerKind("antigravity"), "agy");
  assert.equal(providerKind("google-ai-ultra"), "gemini");
  assert.equal(providerKind("Google AI Ultra"), "gemini");

  // Existing pay-per-use providers remain intact.
  assert.equal(providerKind("gemini"), "gemini");
  assert.equal(providerKind("meta"), "meta");
  assert.equal(providerKind("vercel"), "vercel");
  assert.equal(providerKind("fireworks"), "fireworks");
  assert.equal(providerKind("opengateway"), "opengateway");
  assert.equal(providerKind("openrouter"), "openrouter");

  // Unsupported / untrusted providers return undefined.
  assert.equal(providerKind("codex"), undefined);
  assert.equal(providerKind(""), undefined);
  assert.equal(providerKind(null), undefined);
  assert.equal(providerKind(undefined), undefined);
  assert.equal(providerKind("javascript:alert(1)"), undefined);
});

test("oracle: claude static rates resolve canonical models, dot variants, prefixes, and thinking suffixes", () => {
  const claude = providerKind("claude");
  assert.ok(claude, "providerKind('claude') must be defined");

  const opus = findModelRate(claude, "claude-opus-5-5");
  assert.deepEqual(opus, { input: 4, output: 20, cacheRead: 0.2, cacheWrite: 5 });
  const opus56 = findModelRate(claude, "claude-opus-5-6");
  assert.deepEqual(opus56, { input: 4, output: 20, cacheRead: 0.2, cacheWrite: 5 });

  const sonnet = findModelRate(claude, "claude-sonnet-5-5");
  assert.deepEqual(sonnet, { input: 2, output: 10, cacheRead: 0.2, cacheWrite: 2.5 });

  const haiku = findModelRate(claude, "claude-haiku-5-5");
  assert.deepEqual(haiku, { input: 0.1, output: 0.5, cacheRead: 0.01, cacheWrite: 0.125 });

  const fable = findModelRate(claude, "claude-fable-5-2");
  assert.ok(fable, "claude-fable-5-2 must have a static rate");
  assert.equal(fable.input, 10);
  assert.equal(fable.output, 50);
  assert.equal(fable.cacheWrite, 12.5);
  assert.ok(fable.cacheRead === 1 || fable.cacheRead === 0.25, `unexpected fable cacheRead: ${fable.cacheRead}`);

  // Dot variants, provider prefixes, date suffixes, and effort/thinking suffixes.
  const variants = [
    "claude-opus-5.5",
    "anthropic/claude-opus-5-5",
    "agy/claude-opus-5-5",
    "claude-opus-5-5-high",
    "claude-opus-5-5-medium",
    "claude-opus-5-5-low",
    "claude-opus-5-5-xhigh",
    "claude-opus-5-5-thinking",
    "claude-opus-5-5(high)",
    "claude-opus-5-5(16384)",
    "claude-opus-5-5-20260514",
    "claude-opus-5-5-2026-05-14",
  ];
  for (const model of variants) {
    const rate = findModelRate(claude, model);
    assert.ok(rate, `expected claude rate for ${model}`);
    assert.equal(rate.input, 4, `input rate for ${model}`);
    assert.equal(rate.output, 20, `output rate for ${model}`);
  }

  const opus56Variants = [
    "claude-opus-5.6",
    "anthropic/claude-opus-5-6",
    "claude-opus-5-6-high",
    "claude-opus-5-6-xhigh",
    "claude-opus-5-6(high)",
    "claude-opus-5-6-20261221",
    "claude-opus-5-6-2026-12-21",
  ];
  for (const model of opus56Variants) {
    const rate = findModelRate(claude, model);
    assert.ok(rate, `expected claude rate for ${model}`);
    assert.equal(rate.input, 4, `input rate for ${model}`);
    assert.equal(rate.output, 20, `output rate for ${model}`);
  }

  // Regression guard: -max models on Fireworks and Vercel must not be broken by effort-suffix stripping.
  assert.equal(findModelRate("fireworks", "qwen4-max")?.input, 1.5);
  assert.equal(findModelRate("vercel", "alibaba/qwen4-max")?.input, 1.5);
});

test("oracle: agy, agy-host, and google-ai-ultra resolve Gemini and Claude models and reject unknown models", () => {
  const agy = providerKind("agy");
  assert.ok(agy, "providerKind('agy') must be defined");
  assert.equal(providerKind("agy-host"), agy);

  assert.equal(findModelRate(agy, "agy/gemini-4-neon")?.input, 3);
  assert.equal(findModelRate(agy, "agy/gemini-4-hydrogen")?.input, 1.5);
  assert.equal(findModelRate(agy, "agy/gemini-4-carbon")?.input, 4);
  assert.equal(findModelRate(agy, "agy/gemini-3.8-flash")?.input, 0.75);
  assert.equal(findModelRate(agy, "agy/claude-opus-5-5")?.input, 4);
  assert.equal(findModelRate(agy, "agy/claude-sonnet-5-5-high")?.input, 2);
  assert.equal(findModelRate(agy, "agy/claude-haiku-5-5(low)")?.input, 0.1);
  assert.equal(findModelRate(agy, "gemini-4-neon-high")?.input, 3);
  assert.equal(findModelRate(agy, "agy/nonexistent-model-xyz"), undefined);

  // google-ai-ultra maps to gemini and handles effort/thinking suffixes.
  const ultra = estimateUsageCost(
    usage({
      requests: 2,
      input_tokens: 1_000_000,
      output_tokens: 500_000,
      models: [
        {
          model: "gemini-4-neon-high",
          requests: 2,
          input_tokens: 1_000_000,
          output_tokens: 500_000,
        },
      ],
    }),
    "google-ai-ultra",
  );
  assert.equal(ultra.status, "ok");
  if (ultra.status === "ok") {
    // 1M * 3 + 0.5M * 15 = 10.50
    approxEqual(ultra.usd, 10.5, "google-ai-ultra usd");
  }

  // Unknown models on subscription accounts still fail closed as unavailable.
  const unknown = estimateUsageCost(
    usage({
      requests: 1,
      input_tokens: 10_000,
      models: [{ model: "agy/unknown-future-model", requests: 1, input_tokens: 10_000 }],
    }),
    "agy",
  );
  assert.equal(unknown.status, "unavailable");
});

test("oracle: OMP Wrapped cacheSaved formula computes exact savings minus cache write premium", () => {
  // Claude Opus 5.5: input=4, output=20, cacheRead=0.2, cacheWrite=5
  // uncachedPrompt = (1 + 2 + 1) * 4 = 16.00
  // cachedPrompt   = 1*4 + 2*0.2 + 1*5 = 9.40
  // cacheSaved     = 16.00 - 9.40 = 6.60
  // apiCost (usd)  = 9.40 + 0.5*20 = 19.40
  const claudeEst = estimateUsageCost(
    usage({
      requests: 5,
      input_tokens: 1_000_000,
      output_tokens: 500_000,
      cache_read_tokens: 2_000_000,
      cache_write_tokens: 1_000_000,
      models: [
        {
          model: "claude-opus-5-5-high",
          requests: 5,
          input_tokens: 1_000_000,
          output_tokens: 500_000,
          cache_read_tokens: 2_000_000,
          cache_write_tokens: 1_000_000,
        },
      ],
    }),
    "claude",
  ) as CostEstimateWithCache;
  assert.equal(claudeEst.status, "ok");
  approxEqual(claudeEst.usd, 19.4, "claude apiCost");
  approxEqual(claudeEst.cacheSaved, 6.6, "claude cacheSaved");

  // Gemini 4 Neon: input=3, output=15, cacheRead=0.15, cacheWrite defaults to input=3
  // uncachedPrompt = (1 + 1 + 1) * 3 = 9.00
  // cachedPrompt   = 1*3 + 1*0.15 + 1*3 = 6.15
  // cacheSaved     = 9.00 - 6.15 = 2.85
  // apiCost (usd)  = 6.15 + 1*15 = 21.15
  const geminiEst = estimateUsageCost(
    usage({
      requests: 1,
      input_tokens: 1_000_000,
      output_tokens: 1_000_000,
      cache_read_tokens: 1_000_000,
      cache_write_tokens: 1_000_000,
      models: [
        {
          model: "gemini-4-neon",
          requests: 1,
          input_tokens: 1_000_000,
          output_tokens: 1_000_000,
          cache_read_tokens: 1_000_000,
          cache_write_tokens: 1_000_000,
        },
      ],
    }),
    "gemini",
  ) as CostEstimateWithCache;
  assert.equal(geminiEst.status, "ok");
  approxEqual(geminiEst.usd, 21.15, "gemini apiCost");
  approxEqual(geminiEst.cacheSaved, 2.85, "gemini cacheSaved");

  // Write-only Claude session: cacheWriteRate (5) > inputRate (4) => signed cacheSaved = -1.00
  const writeOnly = estimateUsageCost(
    usage({
      requests: 1,
      cache_write_tokens: 1_000_000,
      models: [{ model: "claude-opus-5-5", requests: 1, cache_write_tokens: 1_000_000 }],
    }),
    "claude",
  ) as CostEstimateWithCache;
  assert.equal(writeOnly.status, "ok");
  approxEqual(writeOnly.usd, 5.0, "write-only usd");
  approxEqual(writeOnly.cacheSaved, -1.0, "write-only signed cacheSaved");

  // Multi-model net cacheSaved inside one account: +6.60 + (-1.00) = +5.60
  const mixed = estimateUsageCost(
    usage({
      requests: 6,
      input_tokens: 1_000_000,
      output_tokens: 500_000,
      cache_read_tokens: 2_000_000,
      cache_write_tokens: 2_000_000,
      models: [
        {
          model: "claude-opus-5-5",
          requests: 5,
          input_tokens: 1_000_000,
          output_tokens: 500_000,
          cache_read_tokens: 2_000_000,
          cache_write_tokens: 1_000_000,
        },
        {
          model: "claude-opus-5-5",
          requests: 1,
          cache_write_tokens: 1_000_000,
        },
      ],
    }),
    "claude",
  ) as CostEstimateWithCache;
  assert.equal(mixed.status, "ok");
  approxEqual(mixed.usd, 24.4, "mixed usd");
  approxEqual(mixed.cacheSaved, 5.6, "mixed net cacheSaved");

  // Zero usage -> cacheSaved is 0; unavailable -> cacheSaved is null.
  const zero = estimateUsageCost(usage({}), "claude") as CostEstimateWithCache;
  assert.equal(zero.status, "zero");
  assert.equal(zero.cacheSaved, 0);

  const unavail = estimateUsageCost(
    usage({ requests: 1, input_tokens: 100, models: [] }),
    "claude",
  ) as CostEstimateWithCache;
  assert.equal(unavail.status, "unavailable");
  assert.equal(unavail.cacheSaved, null);
});

test("oracle: dynamic override pricing drives both usd and cacheSaved", () => {
  // input=2, output=10, cache_read=0.2, cache_write=2.5
  // uncachedPrompt = (1 + 2 + 1) * 2 = 8.00
  // cachedPrompt   = 1*2 + 2*0.2 + 1*2.5 = 4.90
  // cacheSaved     = 3.10
  const est = estimateUsageCost(
    usage({
      requests: 1,
      input_tokens: 1_000_000,
      cache_read_tokens: 2_000_000,
      cache_write_tokens: 1_000_000,
      models: [
        {
          model: "custom/model-a",
          requests: 1,
          input_tokens: 1_000_000,
          cache_read_tokens: 2_000_000,
          cache_write_tokens: 1_000_000,
          pricing: { input: 2, output: 10, cache_read: 0.2, cache_write: 2.5 },
        },
      ],
    }),
    "opengateway",
  ) as CostEstimateWithCache;
  assert.equal(est.status, "ok");
  approxEqual(est.usd, 4.9, "override usd");
  approxEqual(est.cacheSaved, 3.1, "override cacheSaved");
});

test("oracle: sumEstimates aggregates cacheSaved and preserves backwards compatibility", () => {
  const a: CostEstimateWithCache = { status: "ok", usd: 10, cacheSaved: 4.5 };
  const b: CostEstimateWithCache = { status: "ok", usd: 5, cacheSaved: -1.0 };
  const legacy: CostEstimate = { status: "ok", usd: 2 };
  const total = sumEstimates([a, b, legacy, { status: "zero", usd: 0 }]) as CostEstimateWithCache;
  assert.equal(total.status, "ok");
  approxEqual(total.usd, 17, "sum usd");
  approxEqual(total.cacheSaved, 3.5, "sum cacheSaved");

  const empty = sumEstimates([]) as CostEstimateWithCache;
  assert.equal(empty.status, "zero");
  assert.equal(empty.cacheSaved, 0);

  const failed = sumEstimates([a, { status: "unavailable", usd: null }]) as CostEstimateWithCache;
  assert.equal(failed.status, "unavailable");
  assert.equal(failed.cacheSaved, null);
});

test("oracle: formatCacheSaved formats positive, sub-cent, zero/negative, and unavailable values safely", () => {
  const formatCacheSaved = getFormatCacheSaved();
  assert.equal(formatCacheSaved({ status: "ok", usd: 10, cacheSaved: 6.6 } as CostEstimate), "$6.60");
  assert.equal(formatCacheSaved({ status: "ok", usd: 10, cacheSaved: 0.002 } as CostEstimate), "<$0.01");
  assert.equal(formatCacheSaved({ status: "ok", usd: 10, cacheSaved: 0 } as CostEstimate), "$0.00");
  assert.equal(formatCacheSaved({ status: "ok", usd: 5, cacheSaved: -1.0 } as CostEstimate), "$0.00");
  assert.equal(formatCacheSaved({ status: "zero", usd: 0, cacheSaved: 0 } as CostEstimate), "$0.00");
  assert.equal(formatCacheSaved({ status: "unavailable", usd: null, cacheSaved: null } as CostEstimate), "—");
});

test("oracle: summarizeEstimates supports partial coverage across mixed subscription and pay-per-use accounts", () => {
  const summarizeEstimates = getSummarizeEstimates();

  const full = summarizeEstimates([
    { status: "ok", usd: 10, cacheSaved: 4 } as CostEstimate,
    { status: "ok", usd: 5, cacheSaved: 1.5 } as CostEstimate,
  ]);
  assert.equal(full.status, "ok");
  assert.equal(full.partial, false);
  assert.equal(full.pricedCount, 2);
  assert.equal(full.unpricedCount, 0);
  approxEqual(full.usd, 15, "full usd");
  approxEqual(full.cacheSaved, 5.5, "full cacheSaved");

  const partial = summarizeEstimates([
    { status: "ok", usd: 10, cacheSaved: 4 } as CostEstimate,
    { status: "unavailable", usd: null, cacheSaved: null } as CostEstimate,
  ]);
  assert.equal(partial.status, "ok");
  assert.equal(partial.partial, true);
  assert.equal(partial.pricedCount, 1);
  assert.equal(partial.unpricedCount, 1);
  approxEqual(partial.usd, 10, "partial usd");
  approxEqual(partial.cacheSaved, 4, "partial cacheSaved");

  const nonePriced = summarizeEstimates([{ status: "unavailable", usd: null, cacheSaved: null } as CostEstimate]);
  assert.equal(nonePriced.status, "unavailable");
  assert.equal(nonePriced.partial, false);
  assert.equal(nonePriced.pricedCount, 0);
  assert.equal(nonePriced.unpricedCount, 1);

  const empty = summarizeEstimates([]);
  assert.equal(empty.status, "zero");
  assert.equal(empty.partial, false);
  assert.equal(empty.usd, 0);
  assert.equal(empty.cacheSaved, 0);
});

test("oracle: security invariant — PROVIDER_LINKS stays strictly https allowlisted", () => {
  for (const [kind, links] of Object.entries(PROVIDER_LINKS)) {
    if (!links) continue;
    assert.equal(isHttpsUrl(links.console?.href), true, `${kind} console link must be https://`);
    assert.equal(isHttpsUrl(links.pricing?.href), true, `${kind} pricing link must be https://`);
  }
  assert.equal(providerLinks("javascript:alert(1)"), undefined);
  assert.equal(providerLinks("http://evil.example"), undefined);
  assert.equal(formatUSD(Number.NaN), "—");
  assert.equal(formatEstimate({ status: "unavailable", usd: null }), "Est. unavailable");
});
