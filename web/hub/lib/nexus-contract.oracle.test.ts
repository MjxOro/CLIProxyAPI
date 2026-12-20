import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { estimatePlanPrice, findModelRate } from "./pricing";

const HUB_ROOT = resolve(import.meta.dirname, "..");
const REPO_ROOT = resolve(HUB_ROOT, "../..");

test("oracle: Fireworks Nexus plan price estimates match official docs.fireworks.ai/nexus/plans", () => {
  // Official docs: Pro = $8/mo, Team = $10/seat/mo, Enterprise = usage-based (no fixed monthly fee).
  const pro = estimatePlanPrice({ provider: "fireworks-nexus", planName: "Pro" });
  assert.equal(pro.monthlyUsd, 8, "Nexus Pro monthly fee must be $8");

  const def = estimatePlanPrice({ provider: "fireworks" });
  assert.equal(def.monthlyUsd, 8, "Nexus default tier monthly fee must be $8 (Pro)");

  const team = estimatePlanPrice({ provider: "fireworks-nexus", planName: "Team" });
  assert.equal(team.monthlyUsd, 10, "Nexus Team monthly fee must be $10/seat");

  const enterprise = estimatePlanPrice({ provider: "fireworks-nexus", planName: "Enterprise" });
  assert.equal(enterprise.monthlyUsd, null, "Nexus Enterprise is usage-based, not a fixed $200 fee");
  assert.equal(enterprise.confidence, "none");
});

test("oracle: STATIC_RATES.fireworks covers deepseek-flash-latest alias and 1214-ultrafast preview rates", () => {
  assert.deepEqual(findModelRate("fireworks", "deepseek-flash-latest"), {
    input: 0.3,
    output: 1.2,
    cacheRead: 0.006,
    cacheWrite: undefined,
  });
  assert.deepEqual(findModelRate("fireworks", "accounts/fireworks/routers/deepseek-v4p1-flash-1214-ultrafast"), {
    input: 0.375,
    output: 1.5,
    cacheRead: 0.0075,
    cacheWrite: undefined,
  });
});

test("oracle: Hub API client and subscriptions UI support US residency base_url and document real discovery endpoint", () => {
  const apiSource = readFileSync(resolve(HUB_ROOT, "lib/api/fireworks.ts"), "utf8");
  assert.match(apiSource, /base_url/, "addFireworksKey must accept optional base_url for US residency");

  const uiSource = readFileSync(resolve(HUB_ROOT, "components/views/subscriptions.tsx"), "utf8");
  assert.match(uiSource, /v1\/serverless\/models\?use_cases=coding/, "subscriptions UI must reference the real Nexus discovery endpoint");
  assert.match(uiSource, /addFireworksKey\([^,]+,/, "subscriptions UI must pass selected region base_url to addFireworksKey");
});

test("oracle: config.example.yaml reflects official Nexus discovery endpoint and bare auto ID", () => {
  const cfg = readFileSync(resolve(REPO_ROOT, "config.example.yaml"), "utf8");
  const start = cfg.indexOf("#     # Fireworks Nexus");
  assert.ok(start >= 0, "config.example.yaml missing Fireworks Nexus block");
  const end = cfg.indexOf("# END API KEY EXAMPLES", start);
  const block = cfg.slice(start, end > start ? end : cfg.length);

  assert.match(block, /https:\/\/api\.fireworks\.ai\/v1\/serverless\/models\?use_cases=coding/, "must document GET /v1/serverless/models?use_cases=coding");
  assert.doesNotMatch(block, /Auto-discovers models from GET \/models\b/, "must not claim discovery uses GET /models");
  assert.match(block, /name:\s*"auto"/, "direct Fireworks gateway Nexus Auto entry must use bare model id 'auto'");
  assert.doesNotMatch(block, /name:\s*"accounts\/fireworks\/routers\/auto"/, "direct gateway example must not expand auto to accounts/fireworks/routers/auto (LiteLLM-only quirk)");
  assert.doesNotMatch(block, /thinking:\s*\n#\s*levels:\s*\["none"/, "DeepSeek V4.1 Flash reasoning ladder in nexus-cli starts at 'low', not 'none'");
});
