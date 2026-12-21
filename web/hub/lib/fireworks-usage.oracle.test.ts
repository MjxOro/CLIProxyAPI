import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import {
  activeCreditIndicator,
  baselineModelLabel,
  savingsDetail,
  savingsHeadline,
  usageLeftPercent,
} from "./fireworks-usage";
import { utcDate } from "./format";

const HUB_ROOT = resolve(import.meta.dirname, "..");

test("oracle: FireworksKeySchema declares optional usage and savings objects", () => {
  const src = readFileSync(resolve(HUB_ROOT, "lib/api/hub.ts"), "utf8");
  const usageStart = src.indexOf("export const FireworksUsageSchema");
  assert.ok(usageStart >= 0, "FireworksUsageSchema missing from lib/api/hub.ts");
  const usageBlock = src.slice(usageStart, src.indexOf("});", usageStart) + 3);
  for (const field of ["monthly_used_percent:", "period_end:", "overage_status:", "credit_standing:"]) {
    assert.ok(usageBlock.includes(field), `FireworksUsageSchema missing optional field ${field}`);
  }

  const savingsStart = src.indexOf("export const FireworksSavingsSchema");
  assert.ok(savingsStart >= 0, "FireworksSavingsSchema missing from lib/api/hub.ts");
  const savingsBlock = src.slice(savingsStart, src.indexOf("});", savingsStart) + 3);
  for (const field of ["actual_cost_usd:", "baseline_cost_usd:", "estimated_savings_usd:", "baseline_model:"]) {
    assert.ok(savingsBlock.includes(field), `FireworksSavingsSchema missing optional field ${field}`);
  }

  const keyStart = src.indexOf("export const FireworksKeySchema");
  const keyBlock = src.slice(keyStart, src.indexOf("});", keyStart) + 3);
  assert.ok(keyBlock.includes("usage: opt(FireworksUsageSchema)"), "FireworksKeySchema must decode usage");
  assert.ok(keyBlock.includes("savings: opt(FireworksSavingsSchema)"), "FireworksKeySchema must decode savings");
});

test("oracle: usageLeftPercent clamps to 0..100 and ignores missing/non-finite data", () => {
  assert.equal(usageLeftPercent(1.088068575), 99);
  assert.equal(usageLeftPercent(42.5), 58);
  assert.equal(usageLeftPercent(100), 0);
  assert.equal(usageLeftPercent(140), 0);
  assert.equal(usageLeftPercent(0), 100);
  assert.equal(usageLeftPercent(null), null);
  assert.equal(usageLeftPercent(undefined), null);
  assert.equal(usageLeftPercent(Number.NaN), null);
});

test("oracle: activeCreditIndicator mirrors nexus-cli resolveActiveCreditIndicator", () => {
  // Under the monthly cap: never show a credit indicator, even when depleted.
  assert.equal(
    activeCreditIndicator({ monthly_used_percent: 42.5, credit_standing: "depleted" }),
    null,
  );
  // At/over the monthly cap: own-wallet standing surfaces a label.
  assert.deepEqual(
    activeCreditIndicator({ monthly_used_percent: 100, credit_standing: "available" }),
    { label: "using credits", tone: "warn" },
  );
  assert.deepEqual(
    activeCreditIndicator({ monthly_used_percent: 104, credit_standing: "depleted" }),
    { label: "credits used up", tone: "bad" },
  );
  // Org-billed, disabled overage, or unknown standing stays silent.
  for (const standing of ["unavailable", "unconfirmed", undefined]) {
    assert.equal(activeCreditIndicator({ monthly_used_percent: 100, credit_standing: standing }), null);
  }
  // 5-hour window reached only matters when monthly is under cap.
  assert.deepEqual(
    activeCreditIndicator({ monthly_used_percent: 10, session_used_percent: 100, credit_standing: "available" }),
    { label: "using credits", tone: "warn" },
  );
  assert.equal(activeCreditIndicator(null), null);
});

test("oracle: savings headline formats Fireworks usageSavings totals against the baseline model", () => {
  assert.equal(baselineModelLabel("claude-opus-5-5"), "Claude Opus 5.5");
  assert.equal(baselineModelLabel("accounts/anthropic/claude-sonnet-4-6"), "Claude Sonnet 4.6");
  assert.equal(baselineModelLabel(""), "baseline");

  assert.equal(
    savingsHeadline({ estimated_savings_usd: 9.372442104, baseline_model: "claude-opus-5-5" }),
    "Saved $9.37 vs Claude Opus 5.5",
  );
  assert.equal(savingsHeadline({ baseline_model: "claude-opus-5-5" }), null);
  assert.equal(savingsHeadline(null), null);

  assert.equal(
    savingsDetail({
      actual_cost_usd: 0.283246296,
      baseline_cost_usd: 9.6556884,
      cache_hit_rate_fraction: 0.9240055911128517,
    }),
    "$0.28 spent vs $9.66 baseline · 92% cache hit",
  );
  assert.equal(savingsDetail({}), "");
  assert.equal(savingsDetail(null), "");
});

test("oracle: utcDate renders plan reset dates in UTC without time of day", () => {
  assert.equal(utcDate("2027-01-20T00:00:00Z"), "Jan 20");
  assert.equal(utcDate("2027-01-20T23:30:00Z"), "Jan 20");
  assert.equal(utcDate(null), "never");
  assert.equal(utcDate("0001-01-01T00:00:00Z"), "never");
});

test("oracle: Fireworks usage component and both views render allowance, reset date, credit standing, and savings", () => {
  const component = readFileSync(resolve(HUB_ROOT, "components/fireworks-usage.tsx"), "utf8");
  for (const needle of [
    "entry.usage",
    "entry.savings",
    "usageLeftPercent",
    "activeCreditIndicator",
    "savingsHeadline",
    "savingsDetail",
    "utcDate(usage.period_end)",
    "Meter",
    "Pill",
  ]) {
    assert.ok(component.includes(needle), `fireworks-usage.tsx must use ${needle}`);
  }
  assert.doesNotMatch(component, /dangerouslySetInnerHTML|\beval\s*\(|new\s+Function\b/);
  assert.doesNotMatch(component, /href=\{[^}]*base_url/, "base_url must never be used as an anchor href");

  for (const view of ["components/views/subscriptions.tsx", "components/views/overview.tsx"]) {
    const src = readFileSync(resolve(HUB_ROOT, view), "utf8");
    assert.match(src, /<FireworksPlanUsage\s+entry=\{(?:entry|account)\}\s*\/>/, `${view} must render FireworksPlanUsage`);
  }
});
