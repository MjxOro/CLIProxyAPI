import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { join, resolve } from "node:path";
import * as pricing from "./pricing";
import type { CostEstimate } from "./pricing";

const HUB_ROOT = resolve(import.meta.dirname, "..");

type BillingRole = "subscription" | "api_key";

interface PlanValueShape {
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
}

interface SavingsEntryShape {
  readonly role: BillingRole;
  readonly estimate: CostEstimate;
  readonly monthlyPriceUsd?: number | null;
}

interface SavingsBreakdownShape {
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

const p = pricing as Record<string, unknown>;

const getPresets = (): ReadonlyArray<number> => {
  const val = p.PLAN_PRICE_PRESETS;
  assert.ok(Array.isArray(val), "pricing.ts must export PLAN_PRICE_PRESETS");
  return val as ReadonlyArray<number>;
};

const getBillingMonthsElapsed = (): ((startedAt: string | null | undefined, nowMs: number) => number) => {
  assert.equal(typeof p.billingMonthsElapsed, "function", "pricing.ts must export billingMonthsElapsed(trackingStartedAt, nowMs)");
  return p.billingMonthsElapsed as (startedAt: string | null | undefined, nowMs: number) => number;
};

const getComputePlanValue = (): ((estimate: CostEstimate, monthlyPriceUsd: number | null | undefined, months?: number) => PlanValueShape) => {
  assert.equal(typeof p.computePlanValue, "function", "pricing.ts must export computePlanValue(estimate, monthlyPriceUsd, months?)");
  return p.computePlanValue as (estimate: CostEstimate, monthlyPriceUsd: number | null | undefined, months?: number) => PlanValueShape;
};

const getFormatSignedUSD = (): ((value: number) => string) => {
  assert.equal(typeof p.formatSignedUSD, "function", "pricing.ts must export formatSignedUSD(value)");
  return p.formatSignedUSD as (value: number) => string;
};

const getSummarizeSavings = (): ((entries: ReadonlyArray<SavingsEntryShape>, options?: { readonly months?: number }) => SavingsBreakdownShape) => {
  assert.equal(typeof p.summarizeSavings, "function", "pricing.ts must export summarizeSavings(entries, options?)");
  return p.summarizeSavings as (entries: ReadonlyArray<SavingsEntryShape>, options?: { readonly months?: number }) => SavingsBreakdownShape;
};

const approxEqual = (actual: number | null | undefined, expected: number, label: string, eps = 1e-9) => {
  assert.equal(typeof actual, "number", `${label}: expected number, got ${String(actual)}`);
  assert.ok(Math.abs((actual as number) - expected) < eps, `${label}: expected ${expected}, got ${actual}`);
};

const DAY_MS = 86_400_000;

test("oracle: PLAN_PRICE_PRESETS covers standard $20 / $100 / $200 tiers", () => {
  assert.deepEqual([...getPresets()], [20, 100, 200]);
});

test("oracle: billingMonthsElapsed uses conservative whole 30-day billing cycles (min 1)", () => {
  const billingMonthsElapsed = getBillingMonthsElapsed();
  const now = Date.UTC(2026, 11, 20, 12, 0, 0);

  // Missing, invalid, future, or non-finite inputs default to 1 billing month.
  assert.equal(billingMonthsElapsed(undefined, now), 1);
  assert.equal(billingMonthsElapsed(null, now), 1);
  assert.equal(billingMonthsElapsed("", now), 1);
  assert.equal(billingMonthsElapsed("not-a-timestamp", now), 1);
  assert.equal(billingMonthsElapsed(new Date(now + 5 * DAY_MS).toISOString(), now), 1);
  assert.equal(billingMonthsElapsed(new Date(now - 90 * DAY_MS).toISOString(), Number.NaN), 1);

  // Whole-month ceiling: paying month 1 up front never understates the subscription bill.
  assert.equal(billingMonthsElapsed(new Date(now).toISOString(), now), 1);
  assert.equal(billingMonthsElapsed(new Date(now - 1 * DAY_MS).toISOString(), now), 1);
  assert.equal(billingMonthsElapsed(new Date(now - 15 * DAY_MS).toISOString(), now), 1);
  assert.equal(billingMonthsElapsed(new Date(now - 30 * DAY_MS).toISOString(), now), 1);
  assert.equal(billingMonthsElapsed(new Date(now - 30.01 * DAY_MS).toISOString(), now), 2);
  assert.equal(billingMonthsElapsed(new Date(now - 60 * DAY_MS).toISOString(), now), 2);
  assert.equal(billingMonthsElapsed(new Date(now - 61 * DAY_MS).toISOString(), now), 3);
  assert.equal(billingMonthsElapsed(new Date(now - 120 * DAY_MS).toISOString(), now), 4);
});

test("oracle: computePlanValue computes API-equiv minus plan cost without double-counting cache", () => {
  const computePlanValue = getComputePlanValue();

  // Profitable $200/mo plan: apiEquiv=$650 (already net of $180 cache discount), uncached=$830.
  // Net cash saved MUST be 650 - 200 = 450, NOT 830 - 200 = 630 or (650 + 180) - 200.
  const profitable = computePlanValue({ status: "ok", usd: 650, cacheSaved: 180 }, 200, 1);
  assert.equal(profitable.status, "ok");
  assert.equal(profitable.monthlyPriceUsd, 200);
  assert.equal(profitable.months, 1);
  approxEqual(profitable.planCostUsd, 200, "planCostUsd");
  approxEqual(profitable.apiEquivUsd, 650, "apiEquivUsd");
  approxEqual(profitable.uncachedApiUsd, 830, "uncachedApiUsd");
  approxEqual(profitable.cacheSavedUsd, 180, "cacheSavedUsd");
  approxEqual(profitable.netSavedUsd, 450, "netSavedUsd");
  approxEqual(profitable.roiMultiple, 3.25, "roiMultiple");
  assert.equal(profitable.partial, false);

  // Overpaid multi-month plan: $200/mo * 2 = $400 fee vs $310 API-equiv => -$90.00 net loss.
  const overpaid = computePlanValue({ status: "ok", usd: 310, cacheSaved: 40, partial: true }, 200, 2);
  assert.equal(overpaid.status, "ok");
  assert.equal(overpaid.months, 2);
  approxEqual(overpaid.planCostUsd, 400, "overpaid planCostUsd");
  approxEqual(overpaid.netSavedUsd, -90, "overpaid netSavedUsd");
  approxEqual(overpaid.roiMultiple, 0.775, "overpaid roiMultiple");
  assert.equal(overpaid.partial, true);

  // Zero usage on $20/mo plan => -$20.00 net, 0x ROI.
  const idle = computePlanValue({ status: "zero", usd: 0, cacheSaved: 0 }, 20, 1);
  assert.equal(idle.status, "ok");
  approxEqual(idle.netSavedUsd, -20, "idle netSavedUsd");
  approxEqual(idle.roiMultiple, 0, "idle roiMultiple");

  // Explicit $0/mo free/promo tier => valid, never Infinity ROI.
  const free = computePlanValue({ status: "ok", usd: 50, cacheSaved: 10 }, 0, 3);
  assert.equal(free.status, "ok");
  approxEqual(free.planCostUsd, 0, "free planCostUsd");
  approxEqual(free.netSavedUsd, 50, "free netSavedUsd");
  assert.equal(free.roiMultiple, null);

  // Invalid / missing plan prices must fail closed as unconfigured (never assumed $0).
  for (const bad of [null, undefined, -1, Number.NaN, Number.POSITIVE_INFINITY]) {
    const unconf = computePlanValue({ status: "ok", usd: 500, cacheSaved: 100 }, bad, 1);
    assert.equal(unconf.status, "unconfigured", `expected unconfigured for ${String(bad)}`);
    assert.equal(unconf.monthlyPriceUsd, null);
    assert.equal(unconf.planCostUsd, null);
    assert.equal(unconf.netSavedUsd, null);
    assert.equal(unconf.roiMultiple, null);
    approxEqual(unconf.apiEquivUsd, 500, "unconfigured apiEquivUsd still visible");
    approxEqual(unconf.cacheSavedUsd, 100, "unconfigured cacheSavedUsd still visible");
  }

  // Unavailable model pricing with configured $100/mo plan: keeps plan fee, no fake -$100 savings.
  const unavail = computePlanValue({ status: "unavailable", usd: null, cacheSaved: null }, 100, 1);
  assert.equal(unavail.status, "unavailable");
  approxEqual(unavail.planCostUsd, 100, "unavailable planCostUsd");
  assert.equal(unavail.apiEquivUsd, null);
  assert.equal(unavail.netSavedUsd, null);
  assert.equal(unavail.roiMultiple, null);

  // Bad months input clamps safely to 1.
  const badMonths = computePlanValue({ status: "ok", usd: 120, cacheSaved: 0 }, 100, Number.NaN);
  assert.equal(badMonths.months, 1);
  approxEqual(badMonths.netSavedUsd, 20, "badMonths netSavedUsd");
});

test("oracle: formatSignedUSD formats positive, negative, sub-cent, zero, -0, and non-finite safely", () => {
  const formatSignedUSD = getFormatSignedUSD();
  assert.equal(formatSignedUSD(450), "+$450.00");
  assert.equal(formatSignedUSD(1234.5), "+$1,234.50");
  assert.equal(formatSignedUSD(0.004), "+<$0.01");
  assert.equal(formatSignedUSD(0), "$0.00");
  assert.equal(formatSignedUSD(-0), "$0.00");
  assert.equal(formatSignedUSD(-0.004), "-<$0.01");
  assert.equal(formatSignedUSD(-90), "-$90.00");
  assert.equal(formatSignedUSD(-1234.567), "-$1,234.57");
  assert.equal(formatSignedUSD(Number.NaN), "—");
  assert.equal(formatSignedUSD(Number.POSITIVE_INFINITY), "—");
  assert.equal(formatSignedUSD(Number.NEGATIVE_INFINITY), "—");
});

test("oracle: summarizeSavings separates subscriptions from API keys and never fabricates savings", () => {
  const summarizeSavings = getSummarizeSavings();

  const mixed: ReadonlyArray<SavingsEntryShape> = [
    { role: "subscription", monthlyPriceUsd: 200, estimate: { status: "ok", usd: 650, cacheSaved: 180 } },
    { role: "subscription", monthlyPriceUsd: 100, estimate: { status: "ok", usd: 250, cacheSaved: 50 } },
    { role: "subscription", monthlyPriceUsd: 20, estimate: { status: "unavailable", usd: null, cacheSaved: null } },
    { role: "api_key", estimate: { status: "ok", usd: 40, cacheSaved: 12 } },
  ];

  const m1 = summarizeSavings(mixed, { months: 1 });
  assert.equal(m1.status, "ok");
  assert.equal(m1.months, 1);
  assert.equal(m1.partial, true);
  assert.equal(m1.configuredPlanCount, 3);
  assert.equal(m1.unconfiguredPlanCount, 0);
  assert.equal(m1.comparablePlanCount, 2);
  assert.equal(m1.unpricedPlanCount, 1);
  assert.equal(m1.unpricedApiKeyCount, 0);
  approxEqual(m1.totalApiEquivUsd, 940, "totalApiEquivUsd");
  approxEqual(m1.planApiEquivUsd, 900, "planApiEquivUsd");
  approxEqual(m1.planTotalApiEquivUsd, 900, "planTotalApiEquivUsd");
  approxEqual(m1.planUncachedApiEquivUsd, 1130, "planUncachedApiEquivUsd");
  approxEqual(m1.planCostUsd, 320, "planCostUsd (includes unpriced Codex $20)");
  approxEqual(m1.comparablePlanCostUsd, 300, "comparablePlanCostUsd (excludes unpriced Codex)");
  approxEqual(m1.planNetSavedUsd, 600, "planNetSavedUsd = 900 - 300");
  approxEqual(m1.planRoiMultiple, 3, "planRoiMultiple = 900 / 300");
  approxEqual(m1.planCacheSavedUsd, 230, "planCacheSavedUsd");
  approxEqual(m1.apiKeySpendUsd, 40, "apiKeySpendUsd");
  approxEqual(m1.apiKeyCacheSavedUsd, 12, "apiKeyCacheSavedUsd");
  approxEqual(m1.totalCacheSavedUsd, 242, "totalCacheSavedUsd");

  const m2 = summarizeSavings(mixed, { months: 2 });
  approxEqual(m2.planCostUsd, 640, "2mo planCostUsd");
  approxEqual(m2.comparablePlanCostUsd, 600, "2mo comparablePlanCostUsd");
  approxEqual(m2.planNetSavedUsd, 300, "2mo planNetSavedUsd = 900 - 600");
  approxEqual(m2.planRoiMultiple, 1.5, "2mo planRoiMultiple = 900 / 600");

  // Unconfigured subscription MUST NOT fabricate +$500 cash savings.
  const unconfiguredOnly = summarizeSavings([
    { role: "subscription", monthlyPriceUsd: undefined, estimate: { status: "ok", usd: 500, cacheSaved: 100 } },
  ]);
  assert.equal(unconfiguredOnly.status, "ok");
  assert.equal(unconfiguredOnly.planNetSavedUsd, null);
  assert.equal(unconfiguredOnly.planRoiMultiple, null);
  assert.equal(unconfiguredOnly.unconfiguredPlanCount, 1);
  assert.equal(unconfiguredOnly.comparablePlanCount, 0);
  approxEqual(unconfiguredOnly.planTotalApiEquivUsd, 500, "planTotalApiEquivUsd");
  approxEqual(unconfiguredOnly.planCacheSavedUsd, 100, "planCacheSavedUsd");
  assert.equal(unconfiguredOnly.partial, true);

  // Unpriced subscription with $200 fee MUST NOT fabricate -$200 net loss.
  const unpricedOnly = summarizeSavings([
    { role: "subscription", monthlyPriceUsd: 200, estimate: { status: "unavailable", usd: null, cacheSaved: null } },
  ]);
  assert.equal(unpricedOnly.status, "unavailable");
  assert.equal(unpricedOnly.planNetSavedUsd, null);
  approxEqual(unpricedOnly.planCostUsd, 200, "unpricedOnly planCostUsd");
  approxEqual(unpricedOnly.comparablePlanCostUsd, 0, "unpricedOnly comparablePlanCostUsd");
  assert.equal(unpricedOnly.unpricedPlanCount, 1);
  assert.equal(unpricedOnly.partial, true);

  // Empty and API-key-only portfolios.
  const empty = summarizeSavings([]);
  assert.equal(empty.status, "zero");
  assert.equal(empty.planNetSavedUsd, null);
  assert.equal(empty.planRoiMultiple, null);
  assert.equal(empty.partial, false);

  const apiOnly = summarizeSavings([
    { role: "api_key", estimate: { status: "ok", usd: 25, cacheSaved: 8 } },
  ]);
  assert.equal(apiOnly.status, "ok");
  assert.equal(apiOnly.planNetSavedUsd, null);
  approxEqual(apiOnly.planCostUsd, 0, "apiOnly planCostUsd");
  approxEqual(apiOnly.apiKeySpendUsd, 25, "apiOnly apiKeySpendUsd");
  approxEqual(apiOnly.apiKeyCacheSavedUsd, 8, "apiOnly apiKeyCacheSavedUsd");
  assert.equal(apiOnly.partial, false);

  // Non-finite estimate fails closed.
  const nonFinite = summarizeSavings([
    { role: "subscription", monthlyPriceUsd: 100, estimate: { status: "ok", usd: Number.POSITIVE_INFINITY, cacheSaved: 0 } },
  ]);
  assert.equal(nonFinite.status, "unavailable");
  assert.equal(nonFinite.planNetSavedUsd, null);
});

test("oracle: accounting invariants hold across deterministic pseudo-random portfolios", () => {
  const summarizeSavings = getSummarizeSavings();
  let seed = 42_1337;
  const next = () => {
    seed = (seed * 1_664_525 + 1_013_904_223) >>> 0;
    return seed / 0x1_0000_0000;
  };
  const tiers = [0, 20, 100, 200];
  for (let trial = 0; trial < 200; trial++) {
    const months = 1 + Math.floor(next() * 4);
    const count = 1 + Math.floor(next() * 5);
    const entries: SavingsEntryShape[] = [];
    for (let i = 0; i < count; i++) {
      const role: BillingRole = next() < 0.7 ? "subscription" : "api_key";
      const usd = Math.round(next() * 50000) / 100;
      // Allow signed cacheSaved (negative when cache writes dominate).
      const cacheSaved = Math.round((next() * 2 - 0.3) * usd * 100) / 100;
      const monthlyPriceUsd = tiers[Math.floor(next() * tiers.length)]!;
      entries.push({
        role,
        monthlyPriceUsd: role === "subscription" ? monthlyPriceUsd : undefined,
        estimate: usd === 0 ? { status: "zero", usd: 0, cacheSaved: 0 } : { status: "ok", usd, cacheSaved },
      });
    }
    const res = summarizeSavings(entries, { months });
    if (res.comparablePlanCount > 0 && res.status !== "unavailable") {
      approxEqual(res.planNetSavedUsd, res.planApiEquivUsd - res.comparablePlanCostUsd, `trial ${trial} equation`, 1e-6);
      approxEqual(res.planUncachedApiEquivUsd - res.planCacheSavedUsd, res.planApiEquivUsd, `trial ${trial} cache decomposition`, 1e-6);
    }
    approxEqual(res.totalCacheSavedUsd, res.planCacheSavedUsd + res.apiKeyCacheSavedUsd, `trial ${trial} cache sum`, 1e-6);
    approxEqual(res.totalApiEquivUsd, res.planTotalApiEquivUsd + res.apiKeySpendUsd, `trial ${trial} api sum`, 1e-6);
  }
});

test("oracle: lib/api/hub.ts schemas expose plan_price_usd, tracking_started_at, and setPlanPrice mutation", () => {
  const hubApi = readFileSync(join(HUB_ROOT, "lib/api/hub.ts"), "utf8");
  assert.match(hubApi, /tracking_started_at\s*:\s*opt\(Schema\.String\)/, "HubSchema must declare tracking_started_at");
  assert.match(hubApi, /trackingStartedAt/, "fetchHub must map tracking_started_at -> trackingStartedAt");

  const planPriceMatches = hubApi.match(/plan_price_usd\s*:\s*opt\(Schema\.Number\)/g) ?? [];
  assert.ok(
    planPriceMatches.length >= 3,
    `expected plan_price_usd on AccountSchema, StencilKeySchema, and FireworksKeySchema (found ${planPriceMatches.length})`,
  );

  assert.match(hubApi, /export\s+const\s+setPlanPrice\b/, "lib/api/hub.ts must export setPlanPrice");
  assert.match(hubApi, /\/observability\/hub\/plan-price/, "setPlanPrice must call /observability/hub/plan-price");
  assert.match(hubApi, /account_id/, "setPlanPrice payload must include account_id");
  assert.match(hubApi, /monthly_usd/, "setPlanPrice payload must include monthly_usd");
});

test("oracle: UI removes vague bare 'saved' labels and renders subscription equation vs cache discount", () => {
  const overview = readFileSync(join(HUB_ROOT, "components/views/overview.tsx"), "utf8");
  const subs = readFileSync(join(HUB_ROOT, "components/views/subscriptions.tsx"), "utf8");
  const payPerUse = readFileSync(join(HUB_ROOT, "components/pay-per-use.tsx"), "utf8");

  // No vague bare "saved $" labels may remain anywhere in the savings views.
  for (const [name, src] of [
    ["overview.tsx", overview],
    ["subscriptions.tsx", subs],
    ["pay-per-use.tsx", payPerUse],
  ] as const) {
    assert.doesNotMatch(
      src,
      />\s*saved\s+\{|·\s*saved\s+\{/,
      `${name} still renders vague bare "saved {...}" instead of "cache saved" / "cache discount" or plan net savings`,
    );
  }

  // Overview computes and displays the subscription equation separately from cache savings.
  assert.match(overview, /\bsummarizeSavings\b/, "overview.tsx must use summarizeSavings");
  assert.match(overview, /\bbillingMonthsElapsed\b/, "overview.tsx must compute elapsed billing months");
  assert.match(overview, /\bformatSignedUSD\b/, "overview.tsx must format net cash savings with sign");
  assert.match(overview, /trackingStartedAt/, "overview.tsx must pass hub.trackingStartedAt to billingMonthsElapsed");
  assert.match(overview, /fireworksKeys[\s\S]*subscription|role:\s*["']subscription["']/, "overview.tsx must classify subscriptions explicitly");
  assert.match(overview, /cache (discount|saved)/i, "overview.tsx must label prompt-cache savings explicitly");
  assert.match(overview, /role=["'](img|meter)["']|<Meter\b/, "overview.tsx must include an accessible plan-vs-API visual bar");

  // Subscriptions view lets users set $20/$100/$200 or custom plan fees via setPlanPrice mutation.
  assert.match(subs, /\bsetPlanPrice\b/, "subscriptions.tsx must wire setPlanPrice");
  assert.match(subs, /\bPLAN_PRICE_PRESETS\b/, "subscriptions.tsx must expose PLAN_PRICE_PRESETS ($20/$100/$200)");
  assert.match(subs, /\bcomputePlanValue\b/, "subscriptions.tsx must show per-account plan value equation");
  assert.match(subs, /\bformatSignedUSD\b/, "subscriptions.tsx must show signed per-account net savings");

  // Security guard: no dangerous DOM injection in updated UI files.
  for (const [name, src] of [
    ["overview.tsx", overview],
    ["subscriptions.tsx", subs],
    ["pay-per-use.tsx", payPerUse],
  ] as const) {
    assert.doesNotMatch(src, /dangerouslySetInnerHTML|\beval\s*\(|new\s+Function\b/, `${name} must not introduce unsafe HTML/JS sinks`);
  }
});
