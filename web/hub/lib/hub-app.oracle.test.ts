import { test } from "node:test";
import assert from "node:assert/strict";
import { existsSync, readdirSync, readFileSync, statSync } from "node:fs";
import { join, resolve } from "node:path";
import { href } from "./route";

const HUB_ROOT = resolve(import.meta.dirname, "..");
const DIST_ROOT = resolve(HUB_ROOT, "../../internal/api/hubweb/dist");

function collectTsFiles(dir: string): string[] {
  if (!existsSync(dir)) return [];
  const results: string[] = [];
  for (const entry of readdirSync(dir)) {
    const full = join(dir, entry);
    const st = statSync(full);
    if (st.isDirectory()) {
      results.push(...collectTsFiles(full));
    } else if ((entry.endsWith(".ts") || entry.endsWith(".tsx")) && !entry.endsWith(".test.ts") && !entry.endsWith(".test.tsx")) {
      results.push(full);
    }
  }
  return results;
}

test("oracle: package.json includes @tanstack/react-query", () => {
  const pkg = JSON.parse(readFileSync(join(HUB_ROOT, "package.json"), "utf8")) as {
    dependencies?: Record<string, string>;
  };
  assert.ok(pkg.dependencies?.["@tanstack/react-query"], "expected @tanstack/react-query in web/hub/package.json dependencies");
});

test("oracle: next.config.ts keeps static export and removes /hub basePath", () => {
  const cfg = readFileSync(join(HUB_ROOT, "next.config.ts"), "utf8");
  assert.match(cfg, /output:\s*["']export["']/, "next.config.ts must keep output: 'export'");
  assert.doesNotMatch(cfg, /basePath:\s*["']\/hub["']/, "next.config.ts must remove basePath: '/hub' so / serves the landing page");
});

test("oracle: App Router multi-route files exist for landing and /hub/* dashboard", () => {
  const requiredPages = [
    "app/page.tsx",
    "app/hub/layout.tsx",
    "app/hub/page.tsx",
    "app/hub/subscriptions/page.tsx",
    "app/hub/usage/page.tsx",
    "app/hub/keys/page.tsx",
    "app/hub/rejected/page.tsx",
  ];
  for (const rel of requiredPages) {
    assert.ok(existsSync(join(HUB_ROOT, rel)), `missing App Router file: web/hub/${rel}`);
  }
});

test("oracle: lib/route.ts uses App Router paths instead of hash routing", () => {
  assert.equal(href("overview"), "/hub/");
  assert.equal(href("subscriptions"), "/hub/subscriptions/");
  assert.equal(href("usage"), "/hub/usage/");
  assert.equal(href("keys"), "/hub/keys/");
  assert.equal(href("rejected"), "/hub/rejected/");

  const routeSrc = readFileSync(join(HUB_ROOT, "lib/route.ts"), "utf8");
  assert.doesNotMatch(routeSrc, /window\.location\.hash|hashchange/, "lib/route.ts must not use hash routing");
});

test("oracle: no legacy hash links remain in app/ or components/", () => {
  const files = [...collectTsFiles(join(HUB_ROOT, "app")), ...collectTsFiles(join(HUB_ROOT, "components"))];
  for (const file of files) {
    const src = readFileSync(file, "utf8");
    assert.doesNotMatch(
      src,
      /href=["']#(overview|subscriptions|usage|keys|rejected)["']/,
      `legacy hash link found in ${file}`,
    );
  }
});

test("oracle: custom useResource hook is replaced by TanStack Query", () => {
  const files = [
    ...collectTsFiles(join(HUB_ROOT, "app")),
    ...collectTsFiles(join(HUB_ROOT, "components")),
    ...collectTsFiles(join(HUB_ROOT, "lib")),
  ];
  for (const file of files) {
    const src = readFileSync(file, "utf8");
    assert.doesNotMatch(src, /\buseResource\b/, `useResource reference still exists in ${file}`);
  }

  const hubContext = readFileSync(join(HUB_ROOT, "lib/hub-context.tsx"), "utf8");
  assert.match(hubContext, /@tanstack\/react-query/, "lib/hub-context.tsx must use @tanstack/react-query");
  assert.match(hubContext, /\buseQuery\b/, "lib/hub-context.tsx must use useQuery");

  const agy = readFileSync(join(HUB_ROOT, "components/agy.tsx"), "utf8");
  assert.match(agy, /@tanstack\/react-query/, "components/agy.tsx must use @tanstack/react-query");
  assert.match(agy, /\buseQuery\b/, "components/agy.tsx must use useQuery");

  const usage = readFileSync(join(HUB_ROOT, "components/views/usage.tsx"), "utf8");
  assert.match(usage, /@tanstack\/react-query/, "components/views/usage.tsx must use @tanstack/react-query");
  assert.match(usage, /\buseQuery\b/, "components/views/usage.tsx must use useQuery");

  const keys = readFileSync(join(HUB_ROOT, "components/views/keys.tsx"), "utf8");
  assert.match(keys, /\buseMutation\b/, "components/views/keys.tsx must use useMutation");

  const subs = readFileSync(join(HUB_ROOT, "components/views/subscriptions.tsx"), "utf8");
  assert.match(subs, /\buseMutation\b/, "components/views/subscriptions.tsx must use useMutation");

  const allSrc = files.map((f) => readFileSync(f, "utf8")).join("\n");
  assert.match(allSrc, /\binvalidateQueries\b/, "mutations must invalidate TanStack Query cache via invalidateQueries");
  assert.match(allSrc, /\bQueryClientProvider\b/, "app must mount QueryClientProvider");
});

test("oracle: security invariant — public landing page does not call management APIs", () => {
  const landing = readFileSync(join(HUB_ROOT, "app/page.tsx"), "utf8");
  assert.doesNotMatch(
    landing,
    /\/v8\/management|fetchHub|useHub\b|HubProvider|components\/app|<App\b/,
    "public landing page app/page.tsx must not mount dashboard App/HubProvider or call management APIs",
  );
});

test("oracle: static export in internal/api/hubweb/dist contains landing, all /hub/* routes, and _next/static", () => {
  const expectedHtml = [
    "index.html",
    "hub/index.html",
    "hub/subscriptions/index.html",
    "hub/usage/index.html",
    "hub/keys/index.html",
    "hub/rejected/index.html",
  ];
  for (const rel of expectedHtml) {
    assert.ok(existsSync(join(DIST_ROOT, rel)), `missing exported static file: internal/api/hubweb/dist/${rel}`);
  }
  const staticDir = join(DIST_ROOT, "_next/static");
  assert.ok(existsSync(staticDir) && readdirSync(staticDir).length > 0, "missing exported _next/static assets in internal/api/hubweb/dist");
});
