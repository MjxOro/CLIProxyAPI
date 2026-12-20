import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { findModelRate, isHttpsUrl, PROVIDER_LINKS, providerKind } from "./pricing";

test("oracle: fireworks nexus pricing covers documented US-only serverless list rates", () => {
  assert.equal(providerKind("fireworks"), "fireworks");
  assert.equal(providerKind("fireworks-nexus"), "fireworks");

  // Official rates from docs.fireworks.ai/serverless/pricing (input / cached / output USD per 1M).
  const cases: ReadonlyArray<readonly [string, number, number, number]> = [
    ["deepseek-v4p1-flash-1017-ultrafast", 1.2, 4.8, 0.024],
    ["deepseek-v4p1-flash-us", 0.45, 1.8, 0.009],
    ["accounts/fireworks/routers/deepseek-v4p1-flash-1017-us", 0.45, 1.8, 0.009],
    ["fireworks/kimi-k3-us", 4.5, 22.5, 0.45],
    ["accounts/fireworks/routers/glm-5p3-us", 2.1, 6.6, 0.39],
  ];
  for (const [model, input, output, cacheRead] of cases) {
    const rate = findModelRate("fireworks", model);
    assert.ok(rate, `missing fireworks rate for ${model}`);
    assert.equal(rate.input, input, `${model} input rate`);
    assert.equal(rate.output, output, `${model} output rate`);
    assert.equal(rate.cacheRead, cacheRead, `${model} cacheRead rate`);
  }
});

test("oracle: fireworks nexus links point to official api-keys, billing, and plans pages", () => {
  assert.equal(PROVIDER_LINKS.fireworks.console?.href, "https://nexus.fireworks.ai/settings/billing");
  assert.equal(PROVIDER_LINKS.fireworks.pricing?.href, "https://nexus.fireworks.ai/plans");
  assert.equal(isHttpsUrl(PROVIDER_LINKS.fireworks.console?.href), true);
  assert.equal(isHttpsUrl(PROVIDER_LINKS.fireworks.pricing?.href), true);

  const subscriptionsPath = resolve(import.meta.dirname, "../components/views/subscriptions.tsx");
  const source = readFileSync(subscriptionsPath, "utf8");
  assert.ok(
    source.includes('docs: "https://nexus.fireworks.ai/settings/api-keys"'),
    "subscriptions.tsx must link fireworks key creation to https://nexus.fireworks.ai/settings/api-keys",
  );
  assert.ok(
    source.includes("app.fireworks.ai"),
    "subscriptions.tsx must note that Nexus accounts/keys are separate from app.fireworks.ai platform keys",
  );
  assert.ok(
    source.includes("us.api.fireworks.ai"),
    "subscriptions.tsx must mention the US residency domain us.api.fireworks.ai",
  );
});
