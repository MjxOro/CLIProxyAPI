import { test } from "node:test";
import assert from "node:assert/strict";
import { compact } from "./format";
import {
  estimatePlanPrice,
  estimateUsageCost,
  findModelRate,
  formatEstimate,
  formatUSD,
  isHttpsUrl,
  PROVIDER_LINKS,
  providerLinks,
  sumEstimates,
  type UsageForCost,
} from "./pricing";

const usage = (over: Partial<UsageForCost>): UsageForCost => ({
  requests: 0,
  input_tokens: 0,
  output_tokens: 0,
  cache_read_tokens: 0,
  cache_write_tokens: 0,
  models: [],
  ...over,
});

test("zero usage and zero tokens format as $0.00", () => {
  assert.equal(formatUSD(0), "$0.00");
  assert.equal(formatEstimate(estimateUsageCost(usage({}), "gemini")), "$0.00");
  assert.equal(
    formatEstimate(
      estimateUsageCost(
        usage({
          requests: 2,
          models: [{ model: "gemini-4-neon", requests: 2, input_tokens: 0, output_tokens: 0 }],
        }),
        "gemini",
      ),
    ),
    "$0.00",
  );
  assert.equal(
    formatEstimate(
      estimateUsageCost(
        usage({
          requests: 5,
          models: [{ model: "muse-spark-1.3", requests: 5, input_tokens: 0, output_tokens: 0 }],
        }),
        "meta",
      ),
    ),
    "$0.00",
  );
  assert.equal(
    formatEstimate(
      estimateUsageCost(
        usage({
          requests: 4,
          models: [{ model: "unknown-model", requests: 4, input_tokens: 0 }],
        }),
        "gemini",
      ),
    ),
    "$0.00",
  );
});

test("sub-cent amounts render as <$0.01 instead of $0.00", () => {
  assert.equal(formatUSD(0.0004), "<$0.01");
  const estimate = estimateUsageCost(
    usage({
      requests: 1,
      input_tokens: 100,
      models: [{ model: "gemini-4-hydrogen", requests: 1, input_tokens: 100 }],
    }),
    "gemini",
  );
  assert.equal(estimate.status, "ok");
  assert.equal(formatEstimate(estimate), "<$0.01");
});

test("calculation multiplies input, output, cache read, and cache write rates", () => {
  const estimate = estimateUsageCost(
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
  );
  assert.equal(estimate.status, "ok");
  if (estimate.status === "ok") {
    // 3 + 15 + 0.15 + 3 (cache write falls back to input rate) = 21.15
    assert.ok(Math.abs(estimate.usd - 21.15) < 1e-9, `usd = ${estimate.usd}`);
  }
  assert.equal(formatEstimate(estimate), "$21.15");
});

test("dynamic discovery pricing overrides static and computes from per-token strings", () => {
  assert.equal(findModelRate("opengateway", "deepseek-v4.1-flash-ultrafast")?.input, 0.3);
  const dynamic = findModelRate("opengateway", "deepseek-v4.1-flash-ultrafast", { input: 0.09, output: 0.36 });
  assert.equal(dynamic?.input, 0.09);
  assert.equal(dynamic?.output, 0.36);
  const estimate = estimateUsageCost(
    usage({
      requests: 1,
      input_tokens: 2_000_000,
      models: [
        {
          model: "deepseek/deepseek-v4.1-flash-ultrafast",
          requests: 1,
          input_tokens: 2_000_000,
          pricing: { input: 0.09, output: 0.36, cache_read: 0.0018 },
        },
      ],
    }),
    "opengateway",
  );
  assert.equal(estimate.status, "ok");
  if (estimate.status === "ok") assert.ok(Math.abs(estimate.usd - 0.18) < 1e-9);
});

test("unknown or unpriced models and missing model breakdown are unavailable", () => {
  const unknown = estimateUsageCost(
    usage({
      requests: 1,
      input_tokens: 1000,
      models: [{ model: "totally-unknown-model", requests: 1, input_tokens: 1000 }],
    }),
    "gemini",
  );
  assert.equal(unknown.status, "unavailable");
  assert.equal(formatEstimate(unknown), "Est. unavailable");

  const noModels = estimateUsageCost(
    usage({ requests: 3, input_tokens: 50_000, models: [] }),
    "fireworks",
  );
  assert.equal(noModels.status, "unavailable");

  const uncovered = estimateUsageCost(
    usage({
      requests: 2,
      input_tokens: 2000,
      models: [{ model: "gemini-4-neon", requests: 1, input_tokens: 1000 }],
    }),
    "gemini",
  );
  assert.equal(uncovered.status, "unavailable");

  const unknownProvider = estimateUsageCost(
    usage({ requests: 1, input_tokens: 10, models: [{ model: "x", requests: 1, input_tokens: 10 }] }),
    "custom-provider",
  );
  assert.equal(unknownProvider.status, "unavailable");
});

test("large totals format without overflow or scientific notation", () => {
  const estimate = estimateUsageCost(
    usage({
      requests: 500,
      input_tokens: 250_000_000,
      output_tokens: 250_000_000,
      models: [
        {
          model: "accounts/fireworks/models/deepseek-v4p1-flash-1214",
          requests: 500,
          input_tokens: 250_000_000,
          output_tokens: 250_000_000,
        },
      ],
    }),
    "fireworks",
  );
  assert.equal(estimate.status, "ok");
  // 250 * 0.15 + 250 * 0.60 = 37.5 + 150 = 187.50
  assert.equal(formatEstimate(estimate), "$187.50");
  assert.equal(formatUSD(1_234_567.891), "$1,234,567.89");
  assert.equal(/e/i.test(formatUSD(500_000_000 * 0.000004)), false);
});

test("negative and NaN token counts are clamped and never produce negative cost", () => {
  const estimate = estimateUsageCost(
    usage({
      requests: -10,
      input_tokens: -500,
      output_tokens: Number.NaN,
      models: [{ model: "gemini-4-neon", requests: -1, input_tokens: -500, output_tokens: Number.NaN }],
    }),
    "gemini",
  );
  assert.equal(estimate.status, "zero");
  assert.equal(formatEstimate(estimate), "$0.00");

  const infinite = estimateUsageCost(
    usage({
      requests: 1,
      input_tokens: Infinity,
      models: [{ model: "gemini-4-neon", requests: 1, input_tokens: Infinity }],
    }),
    "gemini",
  );
  assert.equal(infinite.status, "unavailable");
  assert.equal(formatEstimate(infinite), "Est. unavailable");
});

test("invalid rates never render $NaN or negative USD", () => {
  assert.equal(formatUSD(Number.NaN), "—");
  assert.equal(formatUSD(Number.POSITIVE_INFINITY), "—");
  assert.equal(formatUSD(-5), "—");

  const badRate = estimateUsageCost(
    usage({
      requests: 1,
      input_tokens: 1000,
      models: [{ model: "unknown-model", requests: 1, input_tokens: 1000, pricing: { input: Number.NaN, output: null } }],
    }),
    "gemini",
  );
  assert.equal(badRate.status, "unavailable");
  assert.equal(formatEstimate(badRate), "Est. unavailable");

  const negativeRate = estimateUsageCost(
    usage({
      requests: 1,
      input_tokens: 1000,
      models: [{ model: "unknown-model", requests: 1, input_tokens: 1000, pricing: { input: -1, output: -2 } }],
    }),
    "gemini",
  );
  assert.equal(negativeRate.status, "unavailable");
  assert.equal(formatEstimate(negativeRate), "Est. unavailable");

  const nullUsage = estimateUsageCost(
    usage({ requests: null, input_tokens: null, output_tokens: null, models: [{ model: "gemini-4-neon", input_tokens: null }] }),
    "gemini",
  );
  assert.equal(formatEstimate(nullUsage), "$0.00");

  assert.equal(compact(-5), "0");
  assert.equal(compact(Number.NaN), "0");
  assert.equal(compact(Infinity), "0");
  assert.equal(compact(null), "0");
  assert.equal(compact(1_500_000), "1.5M");
});

test("fireworks upstream paths and aliases resolve configured models", () => {
  const cases: ReadonlyArray<readonly [string, number]> = [
    ["accounts/fireworks/routers/deepseek-v4p1-flash-1214-ultrafast", 0.375],
    ["accounts/fireworks/models/deepseek-v4p1-flash", 0.3],
    ["accounts/fireworks/routers/kimi-k3p1-pro-ultrafast", 5],
    ["accounts/fireworks/models/glm-5p3-flash", 0.15],
    ["accounts/fireworks/models/minimax-m4", 0.8],
    ["accounts/fireworks/models/qwen4-max", 1.5],
    ["fireworks/deepseek-v4.1-flash-ultrafast", 0.375],
    ["fireworks/kimi-k3.1-pro", 2],
    ["fireworks/glm-5.3", 1.4],
    ["fireworks/minimax-m3.1-flash", 0.15],
  ];
  for (const [model, wantInput] of cases) {
    const found = findModelRate("fireworks", model);
    assert.ok(found, `no rate for ${model}`);
    assert.equal(found?.input, wantInput, `input rate for ${model}`);
  }
});

test("openrouter route suffixes resolve to list rates and expose safe links", () => {
  const nitro = findModelRate("openrouter", "deepseek/deepseek-v4.1-flash-1214:nitro");
  assert.equal(nitro?.input, 0.15);
  assert.equal(nitro?.output, 0.6);
  assert.equal(nitro?.cacheRead, 0.003);
  const links = providerLinks("openrouter");
  assert.equal(links?.console?.href, "https://openrouter.ai/settings/credits");
  assert.equal(links?.pricing?.href, "https://openrouter.ai/models");
});

test("meta contributor variants and gemini hero models resolve", () => {
  assert.equal(findModelRate("meta", "muse-wonder-1.0-contributor")?.input, 4);
  assert.equal(findModelRate("meta", "muse-spark-1.3")?.output, 4.25);
  assert.equal(findModelRate("meta", "muse-ember-1.1")?.input, 0.07);
  assert.equal(findModelRate("gemini", "gemini-4-carbon")?.output, 20);
  assert.equal(findModelRate("vercel", "vercel/anthropic/claude-opus-5.5")?.input, 4);
  assert.equal(findModelRate("opengateway", "deepseek/deepseek-v4-pro")?.input, 1.32);
});

test("sumEstimates aggregates and propagates unavailable", () => {
  const ok = sumEstimates([
    { status: "ok", usd: 1.5 },
    { status: "zero", usd: 0 },
    { status: "ok", usd: 2.25 },
  ]);
  assert.equal(ok.status, "ok");
  assert.equal(formatEstimate(ok), "$3.75");
  assert.equal(formatEstimate(sumEstimates([])), "$0.00");
  assert.equal(sumEstimates([{ status: "ok", usd: 1 }, { status: "unavailable", usd: null }]).status, "unavailable");
});

test("provider links are hardcoded https allowlist entries with safe rel targets", () => {
  for (const [kind, links] of Object.entries(PROVIDER_LINKS)) {
    assert.equal(links.console?.href.startsWith("https://"), true, `${kind} console`);
    assert.equal(links.pricing?.href.startsWith("https://"), true, `${kind} pricing`);
  }
  for (const raw of ["gemini", "meta", "vercel", "fireworks", "compat:opengateway", "Fireworks AI"]) {
    const links = providerLinks(raw);
    assert.ok(links, `no links for ${raw}`);
    assert.ok(isHttpsUrl(links.console?.href), `console link for ${raw}`);
  }
  // Untrusted base_url values never become links.
  assert.equal(providerLinks("javascript:alert(1)"), undefined);
  assert.equal(providerLinks("data:text/html,<script>"), undefined);
  assert.equal(providerLinks("https://evil.example/v1"), undefined);
  assert.equal(isHttpsUrl("javascript:alert(1)"), false);
  assert.equal(isHttpsUrl("http://example.com"), false);
});

test("OMP Pass (stencil) usage prices vendor-prefixed models", () => {
  const estimate = estimateUsageCost(
    usage({
      requests: 2,
      input_tokens: 1_000,
      output_tokens: 2_000,
      cache_read_tokens: 500,
      models: [
        { model: "stencil/google/gemini-4-neon", requests: 1, input_tokens: 1_000, output_tokens: 2_000, cache_read_tokens: 500 },
        { model: "anthropic/claude-opus-5-5", requests: 1, input_tokens: 100, output_tokens: 200 },
      ],
    }),
    "stencil",
  );
  assert.equal(estimate.status, "ok");
  if (estimate.status === "ok") {
    // gemini-4-neon: 1000*3 + 2000*15 + 500*0.15 = 33,075 / 1M; opus: 100*4 + 200*20 = 4,400 / 1M
    assert.ok(Math.abs(estimate.usd - 0.037475) < 1e-6, `usd=${estimate.usd}`);
  }
  assert.equal(providerLinks("stencil")?.name, "OMP Pass");
  assert.equal(providerLinks("stencil")?.console?.href, "https://cloud.stencil.so/");
  assert.equal(providerLinks("stencil")?.pricing?.href, "https://cloud.stencil.so/");
  assert.equal(providerLinks("meta")?.console?.href, "https://dev.meta.ai/");
  assert.equal(providerLinks("agy")?.pricing?.href, "https://antigravity.google/pricing/");
});

test("Google AI Ultra tier rules handle parenthesized multipliers", () => {
  assert.equal(estimatePlanPrice({ provider: "google-ai-ultra", planName: "Google AI Ultra (20x)" }).monthlyUsd, 200);
  assert.equal(estimatePlanPrice({ provider: "google-ai-ultra", planName: "Google AI Ultra (5x)" }).monthlyUsd, 100);
});
