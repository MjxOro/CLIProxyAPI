import { test } from "node:test";
import assert from "node:assert/strict";
import { existsSync, readFileSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import { href } from "./route";

const HUB_ROOT = resolve(import.meta.dirname, "..");
const REPO_ROOT = resolve(HUB_ROOT, "../..");
const DIST_ROOT = resolve(REPO_ROOT, "internal/api/hubweb/dist");

const CHUNK_RE = /\/_next\/static\/chunks\/[^"'\s<>\\]+\.js/g;
const LOCAL_IMPORT_RE = /import\s+[^;]*?from\s+["'](@\/|\.\.?\/)([^"']+)["']/g;
const APPROVAL_HEADING = "Approve a terminal sign-in";

function resolveImportPath(fromFile: string, prefix: string, specifier: string): string | undefined {
  const base = prefix === "@/" ? join(HUB_ROOT, specifier) : resolve(dirname(fromFile), specifier);
  for (const candidate of [base, `${base}.tsx`, `${base}.ts`, join(base, "index.tsx"), join(base, "index.ts")]) {
    if (existsSync(candidate)) return candidate;
  }
  return undefined;
}

function findApprovalSources(entryFile: string): ReadonlyArray<{ readonly file: string; readonly source: string }> {
  const entrySource = readFileSync(entryFile, "utf8");
  const files: Array<{ readonly file: string; readonly source: string }> = [{ file: entryFile, source: entrySource }];
  if (entrySource.includes(APPROVAL_HEADING)) return files;
  LOCAL_IMPORT_RE.lastIndex = 0;
  for (const match of entrySource.matchAll(LOCAL_IMPORT_RE)) {
    const prefix = match[1];
    const spec = match[2];
    if (!prefix || !spec || spec.startsWith("lib/api/")) continue;
    const resolved = resolveImportPath(entryFile, prefix, spec);
    if (!resolved) continue;
    const src = readFileSync(resolved, "utf8");
    if (src.includes(APPROVAL_HEADING) || src.includes("approveDevice")) {
      files.push({ file: resolved, source: src });
    }
  }
  return files;
}

function loadRouteChunks(relHtmlPath: string): string {
  const htmlPath = join(DIST_ROOT, relHtmlPath);
  assert.ok(existsSync(htmlPath), `missing exported page: internal/api/hubweb/dist/${relHtmlPath} (run bun run build in web/hub)`);
  const html = readFileSync(htmlPath, "utf8");
  const matches = html.match(CHUNK_RE) ?? [];
  assert.ok(matches.length > 0, `no /_next/static/chunks/*.js references found in ${relHtmlPath}`);
  const unique = [...new Set(matches)];
  return unique
    .map((chunk) => {
      const full = join(DIST_ROOT, chunk.replace(/^\/+/, ""));
      assert.ok(existsSync(full), `missing chunk ${chunk} referenced by ${relHtmlPath}`);
      return readFileSync(full, "utf8");
    })
    .join("\n");
}

// Covers TLA+ ApprovalUIOnlyOnSubscriptions (source level) and keeps manual API keys intact.
test("oracle: device approval UI is removed from keys.tsx without regressing manual machine keys", () => {
  const keysSrc = readFileSync(join(HUB_ROOT, "components/views/keys.tsx"), "utf8");
  assert.doesNotMatch(keysSrc, /@\/lib\/api\/device\b/, "keys.tsx must not import @/lib/api/device");
  assert.doesNotMatch(keysSrc, /\b(DeviceApprovalCard|lookupDevice|approveDevice|denyDevice)\b/, "keys.tsx must not reference device approval UI or APIs");
  assert.ok(!keysSrc.includes(APPROVAL_HEADING), "keys.tsx must not render 'Approve a terminal sign-in'");
  assert.ok(!keysSrc.includes("cliproxy-login"), "keys.tsx must not instruct users to approve cliproxy-login");

  // Manual machine key management remains intact (and satisfies hub-app.oracle.test.ts).
  assert.match(keysSrc, /\buseMutation\b/, "keys.tsx must retain useMutation");
  assert.match(keysSrc, /\bcreateMachine\b/, "keys.tsx must retain createMachine");
  assert.match(keysSrc, /\brevokeMachine\b/, "keys.tsx must retain revokeMachine");
  assert.doesNotMatch(keysSrc, /dangerouslySetInnerHTML|\beval\s*\(|new\s+Function\b/, "keys.tsx must not introduce unsafe HTML/JS sinks");
});

// Covers TLA+ ApprovalUIOnlyOnSubscriptions, NoAutoApproveOnVisit, and static-export safety.
test("oracle: subscriptions view unconditionally mounts device approval UI with safe ?code= auto-lookup", () => {
  const subsPath = join(HUB_ROOT, "components/views/subscriptions.tsx");
  const subsSrc = readFileSync(subsPath, "utf8");
  const sources = findApprovalSources(subsPath);
  const approvalSource = sources.find((s) => s.source.includes(APPROVAL_HEADING));
  assert.ok(approvalSource, "subscriptions.tsx (or a component it imports) must render 'Approve a terminal sign-in'");

  const cardSrc = approvalSource.source;
  for (const symbol of ["lookupDevice", "approveDevice", "denyDevice", "cliproxy-login"]) {
    assert.ok(cardSrc.includes(symbol), `${approvalSource.file} must include ${symbol}`);
  }
  assert.doesNotMatch(cardSrc, /\buseSearchParams\b/, "approval card must use window.location.search in useEffect (useSearchParams breaks Next static export without Suspense)");
  assert.match(cardSrc, /new\s+URLSearchParams\(\s*window\.location\.search\s*\)\.get\(\s*["']code["']\s*\)/, "approval card must auto-read ?code= from window.location.search");

  // Security invariant (TLA+ NoAutoApproveOnVisit): useEffect may only look up, never approve/deny.
  const effects = cardSrc.match(/useEffect\(\s*\(\)\s*=>\s*\{[\s\S]*?\},\s*\[[^\]]*\]\s*\)/g) ?? [];
  assert.ok(effects.length > 0, "approval card must keep useEffect for ?code= auto-lookup");
  for (const effect of effects) {
    assert.doesNotMatch(effect, /\b(approveDevice|denyDevice)\s*\(/, "useEffect must never auto-approve or auto-deny a device login code");
  }

  // Must not gate the approval card behind non-empty accounts so fresh hubs can still approve ?code=.
  const emptyBlock = subsSrc.match(/\{empty\s*&&\s*!connecting\s*\?\s*\([\s\S]*?\)\s*:\s*null\}/)?.[0] ?? "";
  assert.doesNotMatch(emptyBlock, /Approve a terminal sign-in|DeviceApprovalCard/, "approval card must not be hidden inside the empty-state block");
  const fnMatch = cardSrc.match(/function\s+(\w*Device\w*|\w*Approval\w*|\w*Terminal\w*)\s*\(/);
  const tagName = fnMatch?.[1] ?? "DeviceApprovalCard";
  const viewIdx = subsSrc.indexOf("export function SubscriptionsView()");
  assert.ok(viewIdx >= 0, "subscriptions.tsx must export SubscriptionsView");
  const viewSrc = subsSrc.slice(viewIdx);
  const jsxPattern = new RegExp(`<${tagName}\\b`);
  const renderIdx = viewSrc.search(jsxPattern);
  assert.ok(renderIdx >= 0, `SubscriptionsView must render <${tagName} />`);
  const beforeRender = viewSrc.slice(0, renderIdx);
  assert.ok(
    !/\{hub\.[a-zA-Z]+\.length\s*>\s*0\s*\?/.test(beforeRender.slice(beforeRender.lastIndexOf("\n\n"))),
    `SubscriptionsView must mount <${tagName} /> unconditionally (outside provider length guards)`,
  );

  for (const { file, source } of sources) {
    assert.doesNotMatch(source, /dangerouslySetInnerHTML|\beval\s*\(|new\s+Function\b/, `${file} must not introduce unsafe HTML/JS sinks`);
  }
});

// Covers TLA+ ApprovalUIOnlyOnSubscriptions against the real exported static bundle.
test("oracle: static export serves device approval bundle on /hub/subscriptions/ and not /hub/keys/", () => {
  const subsChunks = loadRouteChunks("hub/subscriptions/index.html");
  for (const needle of [APPROVAL_HEADING, "/access/device/approve", "/access/device/deny"]) {
    assert.ok(subsChunks.includes(needle), `dist/hub/subscriptions/index.html chunks missing ${needle}`);
  }

  const keysChunks = loadRouteChunks("hub/keys/index.html");
  for (const forbidden of [APPROVAL_HEADING, "/access/device/approve", "/access/device/deny"]) {
    assert.ok(!keysChunks.includes(forbidden), `dist/hub/keys/index.html chunks must not contain ${forbidden}`);
  }
});

// Covers TLA+ VerificationTargetsSubscriptions across route helpers, backend handler, CLI, and docs.
test("oracle: route helpers, backend handler, CLI, and hub README align on /hub/subscriptions/", () => {
  assert.equal(href("subscriptions"), "/hub/subscriptions/");
  assert.equal(href("keys"), "/hub/keys/");

  const deviceGo = readFileSync(join(REPO_ROOT, "internal/api/handlers/management/device_login.go"), "utf8");
  assert.ok(deviceGo.includes('"/hub/subscriptions/"'), "device_login.go must emit verification_uri '/hub/subscriptions/'");
  assert.ok(deviceGo.includes('"/hub/subscriptions/?code="'), "device_login.go must emit verification_uri_complete '/hub/subscriptions/?code='");
  assert.ok(!deviceGo.includes('"/hub/keys/'), "device_login.go must not emit legacy /hub/keys/ verification URIs");

  const cliGo = readFileSync(join(REPO_ROOT, "cmd/cliproxy-login/main.go"), "utf8");
  assert.ok(!cliGo.includes("/hub/keys/"), "cmd/cliproxy-login/main.go must not hardcode /hub/keys/");

  const readme = readFileSync(join(REPO_ROOT, "deploy/hub/README.md"), "utf8");
  assert.ok(readme.includes("/hub/subscriptions/?code="), "deploy/hub/README.md must document /hub/subscriptions/?code=XXXX-XXXX");
  assert.ok(!readme.includes("/hub/keys/?code="), "deploy/hub/README.md must not reference /hub/keys/?code=");
  assert.doesNotMatch(readme, /API keys\s*(?:\*\*|\)|→|:|-|\s){1,16}Approve a\s+terminal sign-in/i, "deploy/hub/README.md must not point terminal sign-in approval to API keys");
  assert.match(readme, /(Subscriptions|Accounts)[\s\S]{0,40}Approve a\s+terminal sign-in/i, "deploy/hub/README.md must point terminal sign-in approval to Subscriptions/Accounts");
});
