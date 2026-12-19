// Copies the Next.js static export (web/hub/out) into the directory the Go server embeds,
// with version.json naming the build so open dashboards can tell they are out of date.
// The copy is staged in a sibling directory and swapped in under a lock, so a failed or
// concurrent export never leaves dist/ with a missing or partial index.html.
import { cpSync, existsSync, mkdirSync, readFileSync, renameSync, rmSync, writeFileSync } from "node:fs";
import { basename, dirname, join, resolve } from "node:path";

const root = resolve(import.meta.dirname, "..");
const out = join(root, "out");
const dist = resolve(root, "../../internal/api/hubweb/dist");
const parent = dirname(dist);
const base = basename(dist);
const lock = `${dist}.lock`;

async function acquireLock(): Promise<void> {
  const deadline = Date.now() + 60_000;
  for (;;) {
    try {
      mkdirSync(lock);
      return;
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code !== "EEXIST") throw error;
      if (Date.now() > deadline) throw new Error(`timed out waiting for export lock ${lock}`);
      const retry = Promise.withResolvers<void>();
      setTimeout(retry.resolve, 100);
      await retry.promise;
    }
  }
}

async function main(): Promise<void> {
  if (!existsSync(join(out, "index.html"))) {
    console.error(`export missing: ${out}/index.html (did \`next build\` run?)`);
    process.exit(1);
  }
  const build = readFileSync(join(root, ".next", "BUILD_ID"), "utf8").trim();
  if (!build) {
    console.error("export missing Next build id (.next/BUILD_ID)");
    process.exit(1);
  }

  mkdirSync(parent, { recursive: true });
  await acquireLock();
  const suffix = `${process.pid}-${Date.now()}`;
  const stage = `${dist}.tmp-${suffix}`;
  const backup = `${dist}.old-${suffix}`;
  try {
    rmSync(stage, { recursive: true, force: true });
    cpSync(out, stage, { recursive: true });
    if (!existsSync(join(stage, ".gitkeep"))) writeFileSync(join(stage, ".gitkeep"), "");
    const version = JSON.stringify({ build }) + "\n";
    mkdirSync(join(stage, "hub"), { recursive: true });
    writeFileSync(join(stage, "version.json"), version);
    writeFileSync(join(stage, "hub", "version.json"), version);

    let movedOld = false;
    if (existsSync(dist)) {
      renameSync(dist, backup);
      movedOld = true;
    }
    try {
      renameSync(stage, dist);
    } catch (error) {
      if (movedOld) renameSync(backup, dist);
      throw error;
    }
    if (movedOld) rmSync(backup, { recursive: true, force: true });
    console.log(`exported ${out} -> ${dist} (build ${build})`);
  } finally {
    rmSync(stage, { recursive: true, force: true });
    rmSync(lock, { recursive: true, force: true });
  }
}

await main();
