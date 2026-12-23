import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { join, resolve } from "node:path";
import * as pricing from "./pricing";
import type { CostEstimate, PlanValue, SavingsBreakdown, SavingsEntry } from "./pricing";

const HUB_ROOT = resolve(import.meta.dirname, "..");

type PlanPriceSource = "user" | "estimated" | "none";

interface PlanPriceMetaShape {
  readonly provider?: string | null;
  readonly planName?: string | null;
  readonly planStatus?: string | null;
  readonly planExempt?: boolean | null;
  readonly healthDetail?: string | null;
}

interface EstimatedPlanPriceShape {
  readonly monthlyUsd: number | null;
  readonly basis: string;
  readonly confidence: "inferred" | "provider_default" | "none";
}

interface ResolvedPlanPriceShape {
  readonly monthlyUsd: number | null;
  readonly source: PlanPriceSource;
  readonly basis: string | null;
}

interface ExtendedPlanValue extends PlanValue {
  readonly priceSource?: PlanPriceSource;
  readonly priceBasis?: string | null;
}

interface ExtendedSavingsEntry extends SavingsEntry {
  readonly estimatedMonthlyPriceUsd?: number | null;
}

interface ExtendedSavingsBreakdown extends SavingsBreakdown {
  readonly estimatedPlanCount: number;
  readonly estimatedPlanCostUsd: number;
}

interface ComputePlanValueOptions {
  readonly estimatedMonthlyPriceUsd?: number | null;
  readonly priceBasis?: string | null;
}

const p = pricing as Record<string, unknown>;

const getEstimatePlanPrice = (): ((meta: PlanPriceMetaShape) => EstimatedPlanPriceShape) => {
  assert.equal(typeof p.estimatePlanPrice, "function", "pricing.ts must export estimatePlanPrice(meta)");
  return p.estimatePlanPrice as (meta: PlanPriceMetaShape) => EstimatedPlanPriceShape;
};

const getResolvePlanPrice = (): ((userPriceUsd: number | null | undefined, meta?: PlanPriceMetaShape) => ResolvedPlanPriceShape) => {
  assert.equal(typeof p.resolvePlanPrice, "function", "pricing.ts must export resolvePlanPrice(userPriceUsd, meta?)");
  return p.resolvePlanPrice as (userPriceUsd: number | null | undefined, meta?: PlanPriceMetaShape) => ResolvedPlanPriceShape;
};

const getComputePlanValue = (): ((
  estimate: CostEstimate,
  monthlyPriceUsd: number | null | undefined,
  months?: number,
  options?: ComputePlanValueOptions,
) => ExtendedPlanValue) => {
  assert.equal(typeof p.computePlanValue, "function", "pricing.ts must export computePlanValue");
  return p.computePlanValue as (
    estimate: CostEstimate,
    monthlyPriceUsd: number | null | undefined,
    months?: number,
    options?: ComputePlanValueOptions,
  ) => ExtendedPlanValue;
};

const getSummarizeSavings = (): ((
  entries: ReadonlyArray<ExtendedSavingsEntry>,
  options?: { readonly months?: number },
) => ExtendedSavingsBreakdown) => {
  assert.equal(typeof p.summarizeSavings, "function", "pricing.ts must export summarizeSavings");
  return p.summarizeSavings as (
    entries: ReadonlyArray<ExtendedSavingsEntry>,
    options?: { readonly months?: number },
  ) => ExtendedSavingsBreakdown;
};

const approxEqual = (actual: number | null | undefined, expected: number, label: string, eps = 1e-9) => {
  assert.equal(typeof actual, "number", `${label}: expected number, got ${String(actual)}`);
  assert.ok(Math.abs((actual as number) - expected) < eps, `${label}: expected ${expected}, got ${actual}`);
};

test("oracle: estimatePlanPrice infers rough monthly tiers from provider, planName, planStatus, planExempt, and healthDetail", () => {
  const estimatePlanPrice = getEstimatePlanPrice();

  const cases: ReadonlyArray<{
    readonly name: string;
    readonly meta: PlanPriceMetaShape;
    readonly wantUsd: number | null;
    readonly wantConfidence: "inferred" | "provider_default" | "none";
  }> = [
    // Claude tiers
    { name: "claude default", meta: { provider: "claude" }, wantUsd: 20, wantConfidence: "provider_default" },
    { name: "claude pro", meta: { provider: "claude", planName: "Claude Pro" }, wantUsd: 20, wantConfidence: "inferred" },
    { name: "claude max 5x", meta: { provider: "claude", planName: "Max 5x" }, wantUsd: 100, wantConfidence: "inferred" },
    { name: "claude max 20x", meta: { provider: "claude", planName: "Claude Max 20x" }, wantUsd: 200, wantConfidence: "inferred" },
    { name: "claude max unspecified", meta: { provider: "claude", planName: "max" }, wantUsd: 100, wantConfidence: "inferred" },
    { name: "claude team", meta: { provider: "claude", planName: "team" }, wantUsd: 30, wantConfidence: "inferred" },
    { name: "claude free", meta: { provider: "claude", planName: "free" }, wantUsd: 0, wantConfidence: "inferred" },

    // Codex / ChatGPT tiers
    { name: "codex default", meta: { provider: "codex" }, wantUsd: 20, wantConfidence: "provider_default" },
    { name: "codex free", meta: { provider: "codex", planName: "free" }, wantUsd: 0, wantConfidence: "inferred" },
    { name: "codex plus", meta: { provider: "codex", planName: "plus" }, wantUsd: 20, wantConfidence: "inferred" },
    { name: "codex team", meta: { provider: "codex", planName: "team" }, wantUsd: 30, wantConfidence: "inferred" },
    { name: "codex pro", meta: { provider: "codex", planName: "pro" }, wantUsd: 200, wantConfidence: "inferred" },

    // Google AI Ultra / agy / agy-host tiers (I/O 2026: Plus $5, Pro $20, Ultra 5x $100, Ultra 20x $200)
    { name: "google-ai-ultra default", meta: { provider: "google-ai-ultra" }, wantUsd: 100, wantConfidence: "provider_default" },
    { name: "google-ai-ultra explicit", meta: { provider: "google-ai-ultra", planName: "Google AI Ultra" }, wantUsd: 100, wantConfidence: "inferred" },
    { name: "google-ai-ultra 5x", meta: { provider: "google-ai-ultra", planName: "Google AI Ultra 5x" }, wantUsd: 100, wantConfidence: "inferred" },
    { name: "google-ai-ultra 20x", meta: { provider: "google-ai-ultra", planName: "Google AI Ultra 20x" }, wantUsd: 200, wantConfidence: "inferred" },
    { name: "agy-host default", meta: { provider: "agy-host" }, wantUsd: 20, wantConfidence: "provider_default" },
    { name: "agy-host ultra from planName", meta: { provider: "agy-host", planName: "Google AI Ultra" }, wantUsd: 100, wantConfidence: "inferred" },
    { name: "agy-host ultra from legacy healthDetail", meta: { provider: "agy-host", healthDetail: "Plan: Google AI Ultra" }, wantUsd: 100, wantConfidence: "inferred" },
    { name: "agy-host ignores non-Plan healthDetail", meta: { provider: "agy-host", healthDetail: "Gemini 5-hour limit reached (ultra fast)" }, wantUsd: 20, wantConfidence: "provider_default" },
    { name: "agy pro", meta: { provider: "agy", planName: "Google AI Pro" }, wantUsd: 20, wantConfidence: "inferred" },
    { name: "agy plus", meta: { provider: "agy", planName: "Google AI Plus" }, wantUsd: 5, wantConfidence: "inferred" },
    { name: "antigravity free", meta: { provider: "antigravity", planName: "Free" }, wantUsd: 0, wantConfidence: "inferred" },

    // OMP Pass (Stencil Cloud)
    { name: "stencil exempt flag", meta: { provider: "stencil", planName: "OMP Pass", planStatus: "active", planExempt: true }, wantUsd: 0, wantConfidence: "inferred" },
    { name: "stencil exempt status", meta: { provider: "stencil", planName: "OMP Pass", planStatus: "exempt" }, wantUsd: 0, wantConfidence: "inferred" },
    { name: "stencil free status", meta: { provider: "stencil", planName: "OMP Pass", planStatus: "free" }, wantUsd: 0, wantConfidence: "inferred" },
    { name: "stencil base name falls back to default", meta: { provider: "stencil", planName: "OMP Pass", planStatus: "active" }, wantUsd: 20, wantConfidence: "provider_default" },
    { name: "stencil pro", meta: { provider: "stencil", planName: "OMP Pass Pro", planStatus: "active" }, wantUsd: 20, wantConfidence: "inferred" },
    { name: "stencil team", meta: { provider: "stencil", planName: "OMP Pass Team", planStatus: "active" }, wantUsd: 100, wantConfidence: "inferred" },
    { name: "stencil max", meta: { provider: "stencil", planName: "OMP Pass Max", planStatus: "active" }, wantUsd: 200, wantConfidence: "inferred" },
    // Canceled historical plan MUST NOT fabricate $0 fee (would overstate savings).
    { name: "stencil canceled keeps base tier", meta: { provider: "stencil", planName: "OMP Pass", planStatus: "canceled" }, wantUsd: 20, wantConfidence: "provider_default" },

    // Fireworks Nexus
    { name: "fireworks default", meta: { provider: "fireworks" }, wantUsd: 8, wantConfidence: "provider_default" },
    { name: "fireworks-nexus team", meta: { provider: "fireworks-nexus", planName: "Team" }, wantUsd: 10, wantConfidence: "inferred" },
    { name: "fireworks enterprise", meta: { provider: "fireworks", planName: "Enterprise" }, wantUsd: null, wantConfidence: "none" },

    // Kimi
    { name: "kimi default", meta: { provider: "kimi" }, wantUsd: 20, wantConfidence: "provider_default" },
    { name: "kimi-ai max", meta: { provider: "kimi-ai", planName: "Max" }, wantUsd: 100, wantConfidence: "inferred" },
    { name: "kimi free", meta: { provider: "kimi", planName: "free" }, wantUsd: 0, wantConfidence: "inferred" },

    // Pay-per-use / unknown / untrusted providers MUST fail closed (no fabricated subscription fee).
    { name: "unknown provider", meta: { provider: "unknown-corp", planName: "Pro" }, wantUsd: null, wantConfidence: "none" },
    { name: "empty provider", meta: { provider: "" }, wantUsd: null, wantConfidence: "none" },
    { name: "gemini api key provider", meta: { provider: "gemini" }, wantUsd: null, wantConfidence: "none" },
    { name: "meta api key provider", meta: { provider: "meta" }, wantUsd: null, wantConfidence: "none" },
    { name: "vercel api key provider", meta: { provider: "vercel" }, wantUsd: null, wantConfidence: "none" },
    { name: "openrouter api key provider", meta: { provider: "openrouter" }, wantUsd: null, wantConfidence: "none" },
    { name: "untrusted provider string", meta: { provider: "javascript:alert(1)" }, wantUsd: null, wantConfidence: "none" },
  ];

  for (const tc of cases) {
    const got = estimatePlanPrice(tc.meta);
    assert.equal(got.monthlyUsd, tc.wantUsd, `${tc.name}: monthlyUsd`);
    assert.equal(got.confidence, tc.wantConfidence, `${tc.name}: confidence`);
    if (tc.wantUsd !== null) {
      assert.ok(got.basis.length > 0, `${tc.name}: basis must explain the estimate`);
      assert.match(got.basis, /est/i, `${tc.name}: basis must clearly label itself as an estimate`);
    } else {
      assert.equal(got.basis, "", `${tc.name}: unknown estimate must have empty basis`);
    }
  }
});

test("oracle: estimatePlanPrice handles adversarial long strings safely without crashing or backtracking", () => {
  const estimatePlanPrice = getEstimatePlanPrice();
  const huge = "a".repeat(100_000) + " max 20x " + "b".repeat(100_000);
  const start = performance.now();
  const res = estimatePlanPrice({
    provider: "claude",
    planName: huge,
    planStatus: "x".repeat(50_000),
    healthDetail: "Plan: " + "y".repeat(50_000),
  });
  const elapsedMs = performance.now() - start;
  assert.ok(elapsedMs < 50, `estimatePlanPrice took too long on adversarial input: ${elapsedMs.toFixed(1)}ms`);
  assert.equal(typeof res.monthlyUsd === "number" || res.monthlyUsd === null, true);
  assert.ok(res.basis.length <= 128, "basis must stay bounded in length");
});

test("oracle: resolvePlanPrice gives strict precedence to user plan_price_usd (including explicit 0)", () => {
  const resolvePlanPrice = getResolvePlanPrice();

  // Explicit user price (even $0) always wins over estimated tier.
  const userZero = resolvePlanPrice(0, { provider: "google-ai-ultra", planName: "Google AI Ultra" });
  assert.deepEqual(userZero, { monthlyUsd: 0, source: "user", basis: null });

  const userCustom = resolvePlanPrice(150, { provider: "claude", planName: "Pro" });
  assert.deepEqual(userCustom, { monthlyUsd: 150, source: "user", basis: null });

  // Invalid / missing user prices fall back to rough estimate when available.
  for (const bad of [null, undefined, -1, Number.NaN, Number.POSITIVE_INFINITY]) {
    const fallback = resolvePlanPrice(bad, { provider: "codex", planName: "pro" });
    assert.equal(fallback.monthlyUsd, 200, `fallback monthlyUsd for ${String(bad)}`);
    assert.equal(fallback.source, "estimated", `fallback source for ${String(bad)}`);
    assert.ok(fallback.basis && /est/i.test(fallback.basis), `fallback basis for ${String(bad)}`);
  }

  // Unknown provider without user price resolves to none.
  const unknown = resolvePlanPrice(undefined, { provider: "custom-compat" });
  assert.deepEqual(unknown, { monthlyUsd: null, source: "none", basis: null });

  // Omitted meta without user price resolves to none.
  const noMeta = resolvePlanPrice(undefined);
  assert.deepEqual(noMeta, { monthlyUsd: null, source: "none", basis: null });
});

test("oracle: computePlanValue supports optional estimated monthly price without breaking unconfigured default", () => {
  const computePlanValue = getComputePlanValue();

  // Without 4th argument, missing price stays strictly unconfigured (preserves savings.oracle.test.ts).
  const strict = computePlanValue({ status: "ok", usd: 500, cacheSaved: 100 }, undefined, 1);
  assert.equal(strict.status, "unconfigured");
  assert.equal(strict.netSavedUsd, null);

  // With estimated monthly fee: computes netSavedUsd without double-counting cache savings.
  const estimated = computePlanValue(
    { status: "ok", usd: 650, cacheSaved: 180 },
    undefined,
    2,
    { estimatedMonthlyPriceUsd: 100, priceBasis: "Claude Max est." },
  );
  assert.equal(estimated.status, "ok");
  assert.equal(estimated.priceSource, "estimated");
  assert.equal(estimated.priceBasis, "Claude Max est.");
  approxEqual(estimated.monthlyPriceUsd, 100, "estimated monthlyPriceUsd");
  approxEqual(estimated.planCostUsd, 200, "estimated planCostUsd");
  approxEqual(estimated.netSavedUsd, 450, "estimated netSavedUsd = 650 - 200");
  approxEqual(estimated.roiMultiple, 3.25, "estimated roiMultiple");

  // User override (including $0) beats estimated option.
  const overridden = computePlanValue(
    { status: "ok", usd: 120, cacheSaved: 20 },
    0,
    1,
    { estimatedMonthlyPriceUsd: 250, priceBasis: "Google AI Ultra est." },
  );
  assert.equal(overridden.status, "ok");
  assert.equal(overridden.priceSource, "user");
  assert.equal(overridden.priceBasis, null);
  approxEqual(overridden.planCostUsd, 0, "overridden planCostUsd");
  approxEqual(overridden.netSavedUsd, 120, "overridden netSavedUsd");
  assert.equal(overridden.roiMultiple, null);

  // Unavailable model pricing with estimated fee MUST NOT fabricate a negative loss.
  const unpriced = computePlanValue(
    { status: "unavailable", usd: null, cacheSaved: null },
    undefined,
    1,
    { estimatedMonthlyPriceUsd: 200, priceBasis: "ChatGPT Pro est." },
  );
  assert.equal(unpriced.status, "unavailable");
  assert.equal(unpriced.priceSource, "estimated");
  approxEqual(unpriced.planCostUsd, 200, "unpriced estimated planCostUsd");
  assert.equal(unpriced.netSavedUsd, null);
  assert.equal(unpriced.roiMultiple, null);

  // Invalid negative / non-finite estimated price fails closed as unconfigured.
  for (const bad of [-5, Number.NaN, Number.POSITIVE_INFINITY]) {
    const badEst = computePlanValue(
      { status: "ok", usd: 300, cacheSaved: 50 },
      undefined,
      1,
      { estimatedMonthlyPriceUsd: bad, priceBasis: "bad" },
    );
    assert.equal(badEst.status, "unconfigured", `bad estimate ${String(bad)} must fail closed`);
    assert.equal(badEst.netSavedUsd, null);
  }
});

test("oracle: summarizeSavings rolls estimated plan fees into totals with exact row-sum consistency", () => {
  const summarizeSavings = getSummarizeSavings();
  const computePlanValue = getComputePlanValue();

  const entries: ReadonlyArray<ExtendedSavingsEntry> = [
    // User-configured ($200/mo) and priced
    { role: "subscription", monthlyPriceUsd: 200, estimatedMonthlyPriceUsd: 20, estimate: { status: "ok", usd: 650, cacheSaved: 180 } },
    // User $0 override beats estimated $250
    { role: "subscription", monthlyPriceUsd: 0, estimatedMonthlyPriceUsd: 250, estimate: { status: "ok", usd: 50, cacheSaved: 10 } },
    // Estimated fee ($20/mo) and priced
    { role: "subscription", monthlyPriceUsd: null, estimatedMonthlyPriceUsd: 20, estimate: { status: "ok", usd: 120, cacheSaved: 30 } },
    // Estimated fee ($20/mo) and unpriced models
    { role: "subscription", monthlyPriceUsd: undefined, estimatedMonthlyPriceUsd: 20, estimate: { status: "unavailable", usd: null, cacheSaved: null } },
    // Unconfigured (no user price, no estimate) and priced
    { role: "subscription", monthlyPriceUsd: undefined, estimatedMonthlyPriceUsd: null, estimate: { status: "ok", usd: 80, cacheSaved: 10 } },
    // API key (must ignore estimatedMonthlyPriceUsd)
    { role: "api_key", estimatedMonthlyPriceUsd: 999, estimate: { status: "ok", usd: 40, cacheSaved: 12 } },
  ];

  const months = 2;
  const s = summarizeSavings(entries, { months });
  assert.equal(s.status, "ok");
  assert.equal(s.partial, true, "totals using estimated or missing fees must set partial = true");
  assert.equal(s.configuredPlanCount, 2);
  assert.equal(s.estimatedPlanCount, 2);
  assert.equal(s.unconfiguredPlanCount, 1);
  assert.equal(s.comparablePlanCount, 3);
  assert.equal(s.unpricedPlanCount, 1);

  approxEqual(s.estimatedPlanCostUsd, 80, "estimatedPlanCostUsd = (20 + 20) * 2");
  approxEqual(s.planCostUsd, 480, "planCostUsd = (200 + 0 + 20 + 20) * 2");
  approxEqual(s.comparablePlanCostUsd, 440, "comparablePlanCostUsd = (200 + 0 + 20) * 2");
  approxEqual(s.planApiEquivUsd, 820, "planApiEquivUsd = 650 + 50 + 120");
  approxEqual(s.planTotalApiEquivUsd, 900, "planTotalApiEquivUsd = 820 + 80");
  approxEqual(s.planNetSavedUsd, 380, "planNetSavedUsd = 820 - 440");
  approxEqual(s.planRoiMultiple, 820 / 440, "planRoiMultiple");
  approxEqual(s.apiKeySpendUsd, 40, "apiKeySpendUsd");
  approxEqual(s.totalApiEquivUsd, 940, "totalApiEquivUsd");

  // Row-sum invariant: total net savings equals the exact sum of comparable per-row net savings.
  const rowNetSum = entries
    .filter((e) => e.role === "subscription")
    .map((e) => computePlanValue(e.estimate, e.monthlyPriceUsd, months, { estimatedMonthlyPriceUsd: e.estimatedMonthlyPriceUsd }).netSavedUsd)
    .filter((n): n is number => n !== null)
    .reduce((acc, n) => acc + n, 0);
  approxEqual(s.planNetSavedUsd, rowNetSum, "total netSavedUsd must equal sum of comparable subscription rows");

  // Estimated-only portfolio still produces a valid rough net total, marked partial.
  const estOnly = summarizeSavings(
    [{ role: "subscription", estimatedMonthlyPriceUsd: 100, estimate: { status: "ok", usd: 260, cacheSaved: 40 } }],
    { months: 1 },
  );
  assert.equal(estOnly.status, "ok");
  assert.equal(estOnly.configuredPlanCount, 0);
  assert.equal(estOnly.estimatedPlanCount, 1);
  assert.equal(estOnly.unconfiguredPlanCount, 0);
  assert.equal(estOnly.comparablePlanCount, 1);
  approxEqual(estOnly.estimatedPlanCostUsd, 100, "estOnly estimatedPlanCostUsd");
  approxEqual(estOnly.planNetSavedUsd, 160, "estOnly planNetSavedUsd");
  assert.equal(estOnly.partial, true);

  // Deterministic property test: 200 mixed portfolios with user, estimated, unconfigured, unpriced, and api_key rows.
  let seed = 91_8273;
  const next = () => {
    seed = (seed * 1_664_525 + 1_013_904_223) >>> 0;
    return seed / 0x1_0000_0000;
  };
  const choices = [null, undefined, 0, 20, 100, 200, 250] as const;
  for (let trial = 0; trial < 200; trial++) {
    const m = 1 + Math.floor(next() * 4);
    const n = 1 + Math.floor(next() * 6);
    const portfolio: ExtendedSavingsEntry[] = [];
    for (let i = 0; i < n; i++) {
      const role = next() < 0.75 ? "subscription" : "api_key";
      const priced = next() < 0.8;
      const usd = Math.round(next() * 40000) / 100;
      const cacheSaved = Math.round((next() * 1.5 - 0.2) * usd * 100) / 100;
      portfolio.push({
        role,
        monthlyPriceUsd: role === "subscription" ? choices[Math.floor(next() * choices.length)] : undefined,
        estimatedMonthlyPriceUsd: role === "subscription" ? choices[Math.floor(next() * choices.length)] : 50,
        estimate: !priced
          ? { status: "unavailable", usd: null, cacheSaved: null }
          : usd === 0
            ? { status: "zero", usd: 0, cacheSaved: 0 }
            : { status: "ok", usd, cacheSaved },
      });
    }
    const total = summarizeSavings(portfolio, { months: m });
    const subsCount = portfolio.filter((e) => e.role === "subscription").length;
    assert.equal(
      total.configuredPlanCount + total.estimatedPlanCount + total.unconfiguredPlanCount,
      subsCount,
      `trial ${trial}: subscription count partition`,
    );
    const sumRows = portfolio
      .filter((e) => e.role === "subscription")
      .map((e) => computePlanValue(e.estimate, e.monthlyPriceUsd, m, { estimatedMonthlyPriceUsd: e.estimatedMonthlyPriceUsd }).netSavedUsd)
      .filter((v): v is number => v !== null)
      .reduce((acc, v) => acc + v, 0);
    if (total.comparablePlanCount > 0 && total.status !== "unavailable") {
      approxEqual(total.planNetSavedUsd, sumRows, `trial ${trial}: row-sum consistency`, 1e-6);
      approxEqual(total.planNetSavedUsd, total.planApiEquivUsd - total.comparablePlanCostUsd, `trial ${trial}: equation`, 1e-6);
      approxEqual(total.planUncachedApiEquivUsd - total.planCacheSavedUsd, total.planApiEquivUsd, `trial ${trial}: no cache double-count`, 1e-6);
    } else {
      assert.equal(total.planNetSavedUsd, null, `trial ${trial}: non-comparable must not fabricate netSavedUsd`);
    }
  }
});

test("oracle: API schema and UI views wire per-subscription rough estimates and keep override + safety invariants", () => {
  const hubApi = readFileSync(join(HUB_ROOT, "lib/api/hub.ts"), "utf8");
  const overview = readFileSync(join(HUB_ROOT, "components/views/overview.tsx"), "utf8");
  const subs = readFileSync(join(HUB_ROOT, "components/views/subscriptions.tsx"), "utf8");

  // AccountSchema must expose optional plan_name so codex/claude/agy-host tiers flow to the UI.
  const accountSchemaMatch = hubApi.match(/export\s+const\s+AccountSchema\s*=\s*Schema\.Struct\(\{[\s\S]*?\}\);/);
  assert.ok(accountSchemaMatch, "lib/api/hub.ts must declare AccountSchema");
  assert.match(accountSchemaMatch[0], /plan_name\s*:\s*opt\(Schema\.String\)/, "AccountSchema must expose plan_name: opt(Schema.String)");

  // overview.tsx must resolve rough estimates, pass them into summarizeSavings, render estimatedPlanCount
  // in hasSubscriptionPlans, label estimates explicitly, and show Fireworks Nexus rows when present.
  assert.match(overview, /\b(resolvePlanPrice|estimatePlanPrice)\b/, "overview.tsx must use resolvePlanPrice/estimatePlanPrice");
  assert.match(overview, /\bestimatedMonthlyPriceUsd\b/, "overview.tsx must pass estimatedMonthlyPriceUsd into summarizeSavings/computePlanValue");
  assert.match(overview, /\bestimatedPlanCount\b/, "overview.tsx must account for estimatedPlanCount in totals and panel visibility");
  assert.match(overview, /est\.\s*plan net|estimated/i, "overview.tsx must label estimated plan savings clearly as estimates");
  assert.match(overview, /hub\.fireworksKeys\.map\([\s\S]*?Fireworks|FireworksSubscription/, "overview.tsx must render Fireworks Nexus subscription rows when present");

  // subscriptions.tsx must pass planMeta into PlanFeeControl, label estimated equations, and retain setPlanPrice override.
  assert.match(subs, /\b(resolvePlanPrice|estimatePlanPrice)\b/, "subscriptions.tsx must use resolvePlanPrice/estimatePlanPrice");
  assert.match(subs, /\bplanMeta\b/, "subscriptions.tsx must pass plan metadata into PlanFeeControl");
  assert.match(subs, /est\.\s*plan|estimated/i, "subscriptions.tsx must label estimated monthly fees clearly as estimates");
  assert.match(subs, /\bsetPlanPrice\b/, "subscriptions.tsx must retain user override via setPlanPrice");
  assert.match(subs, /\bPLAN_PRICE_PRESETS\b/, "subscriptions.tsx must retain preset buttons");

  // Security & wording invariants across both views.
  for (const [name, src] of [
    ["overview.tsx", overview],
    ["subscriptions.tsx", subs],
  ] as const) {
    assert.doesNotMatch(src, /dangerouslySetInnerHTML|\beval\s*\(|new\s+Function\b/, `${name} must not introduce unsafe HTML/JS sinks`);
    assert.doesNotMatch(src, />\s*saved\s+\{|·\s*saved\s+\{/, `${name} must not render vague bare "saved {...}"`);
  }
});
