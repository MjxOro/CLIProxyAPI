// Copies the Next.js static export (web/hub/out) into the directory the Go server embeds.
import { cpSync, existsSync, mkdirSync, readdirSync, rmSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";

const root = resolve(import.meta.dirname, "..");
const out = join(root, "out");
const dist = resolve(root, "../../internal/api/hubweb/dist");

if (!existsSync(join(out, "index.html"))) {
  console.error(`export missing: ${out}/index.html (did \`next build\` run?)`);
  process.exit(1);
}

mkdirSync(dist, { recursive: true });
for (const entry of readdirSync(dist)) {
  if (entry !== ".gitkeep") rmSync(join(dist, entry), { recursive: true, force: true });
}
cpSync(out, dist, { recursive: true });
if (!existsSync(join(dist, ".gitkeep"))) writeFileSync(join(dist, ".gitkeep"), "");
console.log(`exported ${out} -> ${dist}`);
