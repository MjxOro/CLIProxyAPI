import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { providerLabel, PROVIDERS } from "./domain";

const HUB_ROOT = resolve(import.meta.dirname, "..");

test("oracle: Fireworks Nexus is listed as a connectable Subscription plan provider", () => {
  const entry = PROVIDERS.find((p) => p.id === "fireworks");
  assert.ok(entry, "PROVIDERS in web/hub/lib/domain.ts must include id 'fireworks' so it appears in the Subscription plan connect tab");
  assert.match(entry.label, /Fireworks Nexus/i, "fireworks provider label must say Fireworks Nexus");
  assert.match(entry.hint, /fw_/i, "fireworks provider hint must mention fw_ Nexus key");
  assert.match(providerLabel("fireworks"), /Fireworks Nexus/i, "providerLabel('fireworks') must resolve to Fireworks Nexus");
});

test("oracle: provider-links registers Fireworks Nexus in PLAN_LINKS with https://nexus.fireworks.ai URL", () => {
  const src = readFileSync(resolve(HUB_ROOT, "components/provider-links.tsx"), "utf8");
  const planLinksBlock = src.slice(src.indexOf("const PLAN_LINKS"), src.indexOf("};", src.indexOf("const PLAN_LINKS")) + 2);
  assert.match(planLinksBlock, /\bfireworks\s*:/, "PLAN_LINKS must include fireworks alongside stencil and google-ai-ultra");
  assert.match(planLinksBlock, /https:\/\/nexus\.fireworks\.ai\//, "PLAN_LINKS.fireworks must use an official https://nexus.fireworks.ai/ URL");
});

test("oracle: FireworksKeySchema declares health, health_detail, plan_status, and disabled fields", () => {
  const src = readFileSync(resolve(HUB_ROOT, "lib/api/hub.ts"), "utf8");
  const start = src.indexOf("export const FireworksKeySchema");
  assert.ok(start >= 0, "FireworksKeySchema missing from lib/api/hub.ts");
  const block = src.slice(start, src.indexOf("});", start) + 3);
  for (const field of ["health:", "health_detail:", "plan_status:", "disabled:"]) {
    assert.ok(block.includes(field), `FireworksKeySchema missing optional field ${field}`);
  }
});

test("oracle: subscriptions view exposes FireworksConnectForm under Subscription plan tab and renders subscription health/plan/region", () => {
  const src = readFileSync(resolve(HUB_ROOT, "components/views/subscriptions.tsx"), "utf8");
  // Connect panel subscription-plan integration mirroring StencilConnectForm.
  assert.match(src, /function\s+FireworksConnectForm\b/, "subscriptions.tsx must define FireworksConnectForm for the Subscription plan tab");
  assert.match(src, /p\.id\s*===\s*["']fireworks["']/, "subscriptions.tsx must handle selecting fireworks in the Subscription plan tab");
  assert.match(src, /p\.id\s*===\s*["']stencil["']\s*\|\|\s*p\.id\s*===\s*["']fireworks["']/, "fireworks Subscription plan button must say 'Connect', not 'Sign in'");

  // Subscription row state visibility (health dot, plan tier/status, region/base_url, disabled).
  assert.match(src, /function\s+FireworksSubscriptionRow\b/, "subscriptions.tsx must render Fireworks Nexus entries with FireworksSubscriptionRow instead of generic KeyRow");
  const rowStart = src.indexOf("function FireworksSubscriptionRow");
  const rowBlock = rowStart >= 0 ? src.slice(rowStart, src.indexOf("\nfunction ", rowStart + 10)) : "";
  for (const needle of ["StatusDot", "health_detail", "plan_name", "plan_status", "base_url", "disabled"]) {
    assert.ok(rowBlock.includes(needle), `FireworksSubscriptionRow must render/check ${needle}`);
  }
  assert.match(rowBlock, /PlanFeeControl/, "FireworksSubscriptionRow must keep PlanFeeControl");
  assert.match(rowBlock, /estimateAccountCost\(\s*entry\.token_usage\s*,\s*["']fireworks["']\s*\)/, "FireworksSubscriptionRow must use estimateAccountCost(..., 'fireworks')");

  // Regression & security invariants.
  assert.match(src, /<h2[^>]*>\s*Fireworks Nexus keys\s*<\/h2>/);
  assert.ok(src.includes("onClose()"), "Fireworks connect flow must close panel on success");
  assert.doesNotMatch(src, /href=\{[^}]*base_url/, "base_url must never be used as an anchor href");
  assert.doesNotMatch(src, /dangerouslySetInnerHTML|\beval\s*\(|new\s+Function\b/);
});

test("oracle: overview counts Fireworks Nexus in health KPI, empty-state guard, and displays StatusDot/region", () => {
  const src = readFileSync(resolve(HUB_ROOT, "components/views/overview.tsx"), "utf8");
  assert.match(
    src,
    /const\s+healthy\s*=[\s\S]*?hub\.fireworksKeys\.filter\(/,
    "overview.tsx Health numerator must include hub.fireworksKeys",
  );
  assert.match(
    src,
    /hub\.accounts\.length\s*\+\s*hub\.stencilKeys\.length\s*\+\s*hub\.fireworksKeys\.length/,
    "overview.tsx Health denominator must include hub.fireworksKeys",
  );
  assert.match(
    src,
    /hub\.accounts\.length\s*===\s*0\s*&&\s*hub\.stencilKeys\.length\s*===\s*0\s*&&\s*hub\.fireworksKeys\.length\s*===\s*0/,
    "overview.tsx empty-state guard must include hub.fireworksKeys.length === 0",
  );

  const fnStart = src.indexOf("function FireworksSubscription");
  assert.ok(fnStart >= 0, "overview.tsx missing FireworksSubscription");
  const fnBlock = src.slice(fnStart, src.indexOf("\nexport function ", fnStart));
  for (const needle of ["StatusDot", "health_detail", "base_url"]) {
    assert.ok(fnBlock.includes(needle), `overview.tsx FireworksSubscription must render ${needle}`);
  }
  assert.doesNotMatch(src, /href=\{[^}]*base_url/, "overview.tsx must never use server base_url as an anchor href");
  assert.doesNotMatch(src, /dangerouslySetInnerHTML|\beval\s*\(|new\s+Function\b/);
});
