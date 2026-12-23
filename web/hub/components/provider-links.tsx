import { ExternalLink } from "lucide-react";
import { isHttpsUrl, providerLinks } from "@/lib/pricing";
import { cx } from "./ui";

/** Hardcoded plan-management links for subscription providers; never derived from server data. */
const PLAN_LINKS: Readonly<Record<string, { readonly label: string; readonly href: string }>> = {
  "google-ai-ultra": { label: "Google AI Ultra plan", href: "https://ai.dev/ultra" },
  stencil: { label: "OMP Pass plan", href: "https://cloud.stencil.so/" },
  fireworks: { label: "Fireworks Nexus plan", href: "https://nexus.fireworks.ai/plans" },
};

/**
 * Links to a provider's console/billing and public pricing pages. Hrefs come only from
 * the hardcoded allowlists here and in lib/pricing.ts, never from server-supplied base URLs.
 */
export function ProviderLinks({ provider, className }: { readonly provider: string | null | undefined; readonly className?: string }) {
  const plan = provider ? PLAN_LINKS[provider] : undefined;
  const safePlan = plan && isHttpsUrl(plan.href) ? plan : undefined;
  const links = providerLinks(provider);
  if (!safePlan && (!links || (!links.console && !links.pricing))) return null;
  return (
    <span className={cx("inline-flex flex-wrap items-center gap-x-2.5 gap-y-0.5", className)}>
      {safePlan ? (
        <a
          href={safePlan.href}
          target="_blank"
          rel="noopener noreferrer"
          className="inline-flex items-center gap-1 text-[11px] font-medium text-accent underline underline-offset-2"
        >
          {safePlan.label}
          <ExternalLink aria-hidden className="size-3 shrink-0" />
        </a>
      ) : null}
      {links?.console && links.console.href !== safePlan?.href ? (
        <a
          href={links.console.href}
          target="_blank"
          rel="noopener noreferrer"
          className="inline-flex items-center gap-1 text-[11px] font-medium text-accent underline underline-offset-2"
        >
          {links.name} {links.console.label}
          <ExternalLink aria-hidden className="size-3 shrink-0" />
        </a>
      ) : null}
      {links?.pricing && links.pricing.href !== safePlan?.href && links.pricing.href !== links.console?.href ? (
        <a
          href={links.pricing.href}
          target="_blank"
          rel="noopener noreferrer"
          className="inline-flex items-center gap-1 text-[11px] text-muted underline underline-offset-2 hover:text-fg"
        >
          {links.pricing.label}
          <ExternalLink aria-hidden className="size-3 shrink-0" />
        </a>
      ) : null}
    </span>
  );
}
