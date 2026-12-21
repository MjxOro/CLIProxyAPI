import type { FireworksSavings, FireworksUsage } from "./api/hub";
import { formatUSD } from "./pricing";

export type FireworksCreditIndicator = {
  readonly label: "using credits" | "credits used up";
  readonly tone: "warn" | "bad";
};

/** Whole percent of the plan allowance left; 0 when the cap is reached, null without data. */
export function usageLeftPercent(usedPercent: number | null | undefined): number | null {
  if (typeof usedPercent !== "number" || !Number.isFinite(usedPercent)) return null;
  return Math.max(0, Math.round(100 - Math.max(0, usedPercent)));
}

/**
 * Mirrors nexus-cli resolveActiveCreditIndicator: only surface a credit
 * standing once the monthly (or 5-hour) plan cap is reached, so a depleted
 * wallet under the cap never shows a misleading indicator.
 */
export function activeCreditIndicator(usage: FireworksUsage | null | undefined): FireworksCreditIndicator | null {
  if (!usage) return null;
  const monthly = usage.monthly_used_percent;
  const session = usage.session_used_percent;
  const reached =
    typeof monthly === "number" && monthly >= 100
      ? "monthly"
      : typeof session === "number" && session >= 100
        ? "session"
        : null;
  if (!reached) return null;
  if (usage.credit_standing === "available") return { label: "using credits", tone: "warn" };
  if (usage.credit_standing === "depleted") return { label: "credits used up", tone: "bad" };
  return null;
}

/** Human label for a baseline model id, e.g. "claude-opus-5-5" -> "Claude Opus 5.5". */
export function baselineModelLabel(model: string | null | undefined): string {
  const raw = (model ?? "").trim();
  if (!raw) return "baseline";
  const leaf = raw.split("/").pop() ?? raw;
  const tokens = leaf.split("-").filter(Boolean);
  if (tokens.length === 0) return "baseline";
  let cut = tokens.length;
  while (cut > 0 && /^\d+$/.test(tokens[cut - 1] ?? "")) cut--;
  const words = tokens.slice(0, cut).map((token) => token.charAt(0).toUpperCase() + token.slice(1));
  const version = tokens.slice(cut).join(".");
  if (words.length === 0) return version || "baseline";
  return version ? `${words.join(" ")} ${version}` : words.join(" ");
}

/** "Saved $9.37 vs Claude Opus 5.5" or null when Fireworks returned no savings total. */
export function savingsHeadline(savings: FireworksSavings | null | undefined): string | null {
  if (!savings) return null;
  const saved = savings.estimated_savings_usd;
  if (typeof saved !== "number" || !Number.isFinite(saved)) return null;
  return `Saved ${formatUSD(saved)} vs ${baselineModelLabel(savings.baseline_model)}`;
}

/** Secondary savings detail: actual vs baseline cost and cache hit rate. */
export function savingsDetail(savings: FireworksSavings | null | undefined): string {
  if (!savings) return "";
  const parts: string[] = [];
  const actual = savings.actual_cost_usd;
  const baseline = savings.baseline_cost_usd;
  if (typeof actual === "number" && Number.isFinite(actual) && typeof baseline === "number" && Number.isFinite(baseline)) {
    parts.push(`${formatUSD(actual)} spent vs ${formatUSD(baseline)} baseline`);
  }
  const cacheHit = savings.cache_hit_rate_fraction;
  if (typeof cacheHit === "number" && Number.isFinite(cacheHit)) {
    parts.push(`${Math.round(cacheHit * 100)}% cache hit`);
  }
  return parts.join(" · ");
}
