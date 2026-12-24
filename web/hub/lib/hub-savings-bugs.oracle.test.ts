import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { estimatePlanPrice } from "./pricing";

const HUB_ROOT = resolve(import.meta.dirname, "..");

test("oracle: estimatePlanPrice fails closed for pay-per-use API provider variants", () => {
  const nonSubscriptionProviders = [
    "openai-compatibility",
    "google-ai-studio",
    "gemini-api",
    "gemini-apikey",
    "fireworks-serverless",
    "claude-api",
    "anthropic-api",
  ];
  for (const provider of nonSubscriptionProviders) {
    const got = estimatePlanPrice({ provider });
    assert.deepEqual(
      got,
      { monthlyUsd: null, basis: "", confidence: "none" },
      `pay-per-use provider ${JSON.stringify(provider)} must not fabricate a monthly subscription fee`,
    );
  }
});

test("oracle: estimatePlanPrice tier regexes do not misclassify digits or substrings", () => {
  const cases: ReadonlyArray<{
    readonly name: string;
    readonly provider: string;
    readonly planName: string;
    readonly wantUsd: number;
  }> = [
    { name: "google ultra 5x with 200GB storage text", provider: "google-ai-ultra", planName: "Google AI Ultra 5x 200GB", wantUsd: 100 },
    { name: "claude max with year 2026", provider: "claude", planName: "Claude Max 2026", wantUsd: 100 },
    { name: "codex promo is not ChatGPT Pro", provider: "codex", planName: "promo", wantUsd: 20 },
    { name: "codex non-profit is not ChatGPT Pro", provider: "codex", planName: "non-profit", wantUsd: 20 },
    { name: "codex project is not ChatGPT Pro", provider: "codex", planName: "project", wantUsd: 20 },
  ];
  for (const tc of cases) {
    const got = estimatePlanPrice({ provider: tc.provider, planName: tc.planName });
    assert.equal(got.monthlyUsd, tc.wantUsd, `${tc.name}: got ${JSON.stringify(got)}, want $${tc.wantUsd}`);
  }
});

test("oracle: overview.tsx passes Fireworks planStatus and healthDetail into summarizeSavings", () => {
  const overview = readFileSync(join(HUB_ROOT, "components/views/overview.tsx"), "utf8");
  const fireworksSummaryBlock = overview.match(/hub\.fireworksKeys\.map\(\(entry,\s*i\)\s*=>\s*\(\{[\s\S]*?\}\)\)/);
  assert.ok(fireworksSummaryBlock, "overview.tsx must map hub.fireworksKeys inside summarizeSavings");
  assert.match(
    fireworksSummaryBlock[0],
    /planStatus\s*:\s*entry\.plan_status/,
    "overview.tsx Fireworks summary must pass planStatus: entry.plan_status to match FireworksSubscription row",
  );
  assert.match(
    fireworksSummaryBlock[0],
    /healthDetail\s*:\s*entry\.health_detail/,
    "overview.tsx Fireworks summary must pass healthDetail: entry.health_detail to match FireworksSubscription row",
  );
});

test("oracle: subscriptions.tsx PlanFeeControl labels, state sync, formatting, and OMP Pass fee editor", () => {
  const subs = readFileSync(join(HUB_ROOT, "components/views/subscriptions.tsx"), "utf8");

  // Must not hardcode "est. plan" when estimate is unavailable and the user configured a real price.
  assert.doesNotMatch(
    subs,
    /·\s*est\.\s*plan\s*\$\{value\.monthlyPriceUsd\}/,
    "PlanFeeControl must gate 'est. ' on value.priceSource === 'estimated' in the unavailable branch",
  );

  // Must format monthly price with formatUSD rather than raw template interpolation ($19.5 -> $19.50).
  assert.match(subs, /\bformatUSD\b/, "subscriptions.tsx must import/use formatUSD for monthly plan fees");
  assert.doesNotMatch(
    subs,
    /\$\$\{value\.monthlyPriceUsd\}/,
    "PlanFeeControl must format value.monthlyPriceUsd with formatUSD instead of raw $${value.monthlyPriceUsd}",
  );

  // Must keep custom fee input synchronized with priceUsd when reopening or after save/clear/refresh.
  const planFeeFn = subs.match(/function\s+PlanFeeControl\b[\s\S]*?\n\}/);
  assert.ok(planFeeFn, "subscriptions.tsx must define PlanFeeControl");
  assert.match(
    planFeeFn[0],
    /useEffect\s*\([\s\S]*?\bpriceUsd\b|onClick=\{\(\)\s*=>\s*\{[\s\S]*?setCustom\([\s\S]*?priceUsd/,
    "PlanFeeControl must reset/sync custom input state from priceUsd when priceUsd updates or editor opens",
  );

  // OMP Pass rows must allow setting or clearing the monthly fee even with zero/unavailable usage.
  const stencilRowFn = subs.match(/function\s+StencilSubscriptionRow\b[\s\S]*?\n\}/);
  assert.ok(stencilRowFn, "subscriptions.tsx must define StencilSubscriptionRow");
  assert.doesNotMatch(
    stencilRowFn[0],
    /hasUsage\s*&&\s*estimate\.status\s*!==\s*["']unavailable["']\s*\?\s*\(\s*<PlanFeeControl/,
    "StencilSubscriptionRow must not hide PlanFeeControl when usage is zero or unpriced",
  );
});
