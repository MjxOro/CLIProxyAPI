import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import {
  estimateAccountCost,
  estimateUsageCost,
  findModelRate,
  isHttpsUrl,
  PROVIDER_LINKS,
  providerKind,
} from "./pricing";

const HUB_ROOT = resolve(import.meta.dirname, "..");

test("oracle: Fireworks Nexus is the default provider label while preserving legacy lookup", () => {
  assert.equal(PROVIDER_LINKS.fireworks.name, "Fireworks Nexus");
  assert.equal(PROVIDER_LINKS.fireworks.console?.href, "https://nexus.fireworks.ai/settings/billing");
  assert.equal(PROVIDER_LINKS.fireworks.pricing?.href, "https://nexus.fireworks.ai/plans");
  assert.equal(isHttpsUrl(PROVIDER_LINKS.fireworks.console?.href), true);
  assert.equal(isHttpsUrl(PROVIDER_LINKS.fireworks.pricing?.href), true);

  // Both legacy and Nexus labels resolve to the same provider kind.
  assert.equal(providerKind("fireworks"), "fireworks");
  assert.equal(providerKind("fireworks-nexus"), "fireworks");
  assert.equal(providerKind("Fireworks Nexus"), "fireworks");
  assert.equal(providerKind("Fireworks AI"), "fireworks");

  // Default Nexus DeepSeek V4.1 Flash ultrafast router pricing resolves under full and prefixed IDs.
  const expected = { input: 1.2, output: 4.8, cacheRead: 0.024, cacheWrite: undefined };
  assert.deepEqual(
    findModelRate("fireworks", "accounts/fireworks/routers/deepseek-v4p1-flash-1017-ultrafast"),
    expected,
  );
  assert.deepEqual(findModelRate("fireworks", "fireworks/deepseek-v4p1-flash-1017-ultrafast"), expected);

  // Regression guard for existing pricing.test.ts alias expectations.
  assert.equal(findModelRate("fireworks", "fireworks/deepseek-v4.1-flash-ultrafast")?.input, 0.375);
});

test("oracle: subscriptions view labels Fireworks Nexus consistently with no pay-as-you-go links", () => {
  const source = readFileSync(resolve(HUB_ROOT, "components/views/subscriptions.tsx"), "utf8");
  assert.match(source, /<h2[^>]*>\s*Fireworks Nexus keys\s*<\/h2>/, "subscriptions.tsx heading must say 'Fireworks Nexus keys'");
  assert.doesNotMatch(source, /Fireworks AI/, "subscriptions.tsx must not retain legacy 'Fireworks AI' labels");
  assert.doesNotMatch(source, /app\.fireworks\.ai\/settings\/users\/api-keys/, "subscriptions.tsx must not link key creation to app.fireworks.ai");
  assert.doesNotMatch(source, /fireworks\.ai\/docs\/serverless\/pricing/, "subscriptions.tsx must not link serverless pay-as-you-go pricing");
  assert.ok(source.includes('docs: "https://nexus.fireworks.ai/settings/api-keys"'));
  assert.ok(source.includes("PlanFeeControl"));
  assert.match(source, /estimateAccountCost\(\s*entry\.token_usage\s*,\s*["']fireworks["']\s*\)/);
  assert.doesNotMatch(source, /dangerouslySetInnerHTML|\beval\s*\(|new\s+Function\b/);
});

test("oracle: usage view labels fireworks and fireworks-nexus series as Fireworks Nexus", () => {
  const source = readFileSync(resolve(HUB_ROOT, "components/views/usage.tsx"), "utf8");
  assert.doesNotMatch(source, /Fireworks AI/, "usage.tsx must not render legacy 'Fireworks AI' labels");
  assert.match(source, /case\s+["']fireworks-nexus["']\s*:/, "usage.tsx formatCompatSeriesName must handle fireworks-nexus");
  assert.match(source, /return\s+`Fireworks Nexus\$\{suffix\}`/, "usage.tsx must format fireworks series as 'Fireworks Nexus'");
  assert.match(
    source,
    /names\.set\(\s*k\.auth_id\s*,\s*`Fireworks Nexus \(\$\{k\.hint\}\)`\s*\)/,
    "usage.tsx must label active fireworksKeys as 'Fireworks Nexus (...)'",
  );
  assert.doesNotMatch(source, /dangerouslySetInnerHTML|\beval\s*\(|new\s+Function\b/);
});

test("oracle: overview treats Fireworks Nexus as a subscription via estimateAccountCost", () => {
  const source = readFileSync(resolve(HUB_ROOT, "components/views/overview.tsx"), "utf8");
  assert.match(
    source,
    /const\s+fireworksEstimates[\s\S]*?estimateAccountCost\(\s*entry\.token_usage\s*,\s*["']fireworks["']\s*\)/,
    "overview.tsx must use estimateAccountCost for Fireworks Nexus subscriptions, matching accounts and stencilKeys",
  );
  assert.doesNotMatch(
    source,
    /estimateUsageCost\(\s*entry\.token_usage\s*,\s*["']fireworks["']\s*\)/,
    "overview.tsx must not use pay-per-use estimateUsageCost for Fireworks Nexus",
  );
  assert.doesNotMatch(source, /dangerouslySetInnerHTML|\beval\s*\(|new\s+Function\b/);

  // Behavioral check: legacy unattributed tokens stay partial (not unavailable) under estimateAccountCost.
  const usageWithLegacy = {
    requests: 2,
    input_tokens: 1_000_000,
    output_tokens: 0,
    models: [
      {
        model: "accounts/fireworks/routers/deepseek-v4p1-flash-1017-ultrafast",
        requests: 1,
        input_tokens: 500_000,
        output_tokens: 0,
      },
    ],
  };
  assert.equal(estimateUsageCost(usageWithLegacy, "fireworks").status, "unavailable");
  const acctEst = estimateAccountCost(usageWithLegacy, "fireworks");
  assert.equal(acctEst.status, "ok");
  assert.equal(acctEst.partial, true);
  assert.ok(Math.abs(acctEst.usd - 0.6) < 1e-9, `expected 0.6, got ${acctEst.usd}`);
});
