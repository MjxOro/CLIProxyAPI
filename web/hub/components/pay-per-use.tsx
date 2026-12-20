"use client";

import { estimateUsageCost, formatCacheSaved, formatEstimate } from "@/lib/pricing";
import type { Usage } from "@/lib/api/hub";

/** Estimate label shared by pay-per-use rows: always marked as an estimate. */
export function CostEstimate({ provider, usage }: { readonly provider: string; readonly usage: Usage | null | undefined }) {
  const estimate = estimateUsageCost(usage, provider);
  const text = formatEstimate(estimate);
  const saved = estimate.cacheSaved ?? 0;
  return (
    <span title="Estimated from published list prices; provider billing is authoritative">
      {estimate.status === "unavailable" ? (
        <span className="font-medium text-muted">{text}</span>
      ) : (
        <>
          est. <span className="tnum font-medium text-fg">{text}</span>
          {saved > 0 ? (
            <span className="tnum text-ok"> · cache saved {formatCacheSaved(estimate)}</span>
          ) : null}
        </>
      )}
    </span>
  );
}
