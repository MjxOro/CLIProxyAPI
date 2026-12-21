"use client";

import type { FireworksKey } from "@/lib/api/hub";
import { toneOfUsage } from "@/lib/domain";
import { activeCreditIndicator, savingsDetail, savingsHeadline, usageLeftPercent } from "@/lib/fireworks-usage";
import { utcDate } from "@/lib/format";
import { Meter, Pill } from "./ui";

/**
 * Fireworks Nexus plan allowance and estimated savings, read from the
 * nexusPlanUsage and usageSavings:query endpoints by the hub status handler.
 */
export function FireworksPlanUsage({ entry }: { readonly entry: FireworksKey }) {
  const usage = entry.usage;
  const savings = entry.savings;
  const used = usage?.monthly_used_percent;
  const hasUsed = typeof used === "number" && Number.isFinite(used);
  const left = usageLeftPercent(used);
  const tone = hasUsed ? toneOfUsage(used, used >= 100) : "none";
  const indicator = activeCreditIndicator(usage);
  const headline = savingsHeadline(savings);
  const detail = savingsDetail(savings);
  if (!usage && !headline) return null;
  return (
    <div className="mt-2 grid gap-1.5 pl-3.5">
      {usage && hasUsed ? (
        <div className="min-w-0 max-w-sm">
          <div className="flex flex-wrap items-baseline justify-between gap-x-2 text-[12px]">
            <span className="text-muted">
              Nexus plan usage
              {usage.period_end ? ` · resets ${utcDate(usage.period_end)}` : ""}
            </span>
            <span className="tnum font-medium text-fg">{left}% left</span>
          </div>
          <div className="mt-1">
            <Meter value={Math.max(0, Math.min(100, used))} tone={tone === "none" ? "ok" : tone} label="Nexus monthly plan used" />
          </div>
          {indicator ? (
            <div className="mt-1">
              <Pill tone={indicator.tone}>{indicator.label}</Pill>
            </div>
          ) : null}
        </div>
      ) : null}
      {headline ? (
        <p className="text-[12px] text-muted">
          <span className="font-medium text-ok">{headline}</span>
          {detail ? ` · ${detail}` : ""}
          <span title="Fireworks estimate from its usageSavings API; not an invoice."> · est.</span>
        </p>
      ) : null}
    </div>
  );
}
