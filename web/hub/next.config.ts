import type { NextConfig } from "next";

// Static export served by the Go hub under /hub/. Dev rewrites only apply to `next dev`;
// they are ignored by (and must not be configured for) the export build.
const dev = process.env.NODE_ENV === "development";

// One id per build. Setting it in the environment shares it with Next's build workers; the
// app compares it with /hub/version.json (written by scripts/export.ts) to notice a deploy.
const buildId = (process.env.HUB_BUILD_ID ||= Date.now().toString(36));

const config: NextConfig = {
  output: "export",
  basePath: "/hub",
  trailingSlash: true,
  images: { unoptimized: true },
  reactStrictMode: true,
  generateBuildId: async () => buildId,
  env: { NEXT_PUBLIC_HUB_BUILD_ID: buildId },
  ...(dev
    ? {
        async rewrites() {
          return [{ source: "/v8/:path*", destination: "http://127.0.0.1:8317/v8/:path*", basePath: false as const }];
        },
      }
    : {}),
};

export default config;
