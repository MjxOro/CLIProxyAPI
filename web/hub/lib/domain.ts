import type { Account, QuotaWindow } from "./api/hub";

export const PROVIDERS = [
  { id: "google-ai-ultra", label: "Google AI Ultra (Gemini)", hint: "Your Google AI Ultra plan; monthly allowance, no API key" },
  { id: "agy", label: "Google Antigravity (agy)", hint: "Gemini models through agy on the hub box" },
  { id: "claude", label: "Claude", hint: "Claude Pro / Max subscription" },
  { id: "codex", label: "ChatGPT / Codex", hint: "ChatGPT Plus / Pro / Team subscription" },
  { id: "kimi", label: "Kimi (kimi.com)", hint: "Kimi subscription" },
  { id: "kimi-ai", label: "Kimi (kimi.ai)", hint: "Kimi.ai subscription" },
  { id: "stencil", label: "OMP Pass (Stencil Cloud)", hint: "Subscription plan; paste your sk-omp key to connect" },
  { id: "fireworks", label: "Fireworks Nexus", hint: "Subscription plan; paste your fw_ Nexus API key to connect" },
] as const;

/** Provider id reported by an account -> provider id accepted by /oauth/auth-url. */
export const PROVIDER_LOGIN: Readonly<Record<string, string>> = {
  claude: "claude",
  codex: "codex",
  kimi: "kimi",
  "kimi-ai": "kimi-ai",
  "kimi.ai": "kimi-ai",
  antigravity: "antigravity",
  xai: "xai",
  agy: "agy",
  "google-ai-ultra": "google-ai-ultra",
};

/** Sign-in panel copy per login provider. `codeOnPage` means Google shows a code instead of a callback. */
export const FLOW_COPY: Readonly<Record<string, { readonly accountHint: string; readonly codeOnPage: boolean }>> = {
  "google-ai-ultra": { accountHint: "Use the personal Google account that has the AI Ultra plan.", codeOnPage: false },
  agy: { accountHint: "Use the Google account agy on the hub box should use.", codeOnPage: true },
};

export const providerLabel = (id: string): string => PROVIDERS.find((p) => p.id === id)?.label ?? id;

export type Tone = "ok" | "warn" | "bad" | "info";

export const HEALTH: Readonly<Record<string, { label: string; tone: Tone }>> = {
  sign_in: { label: "Needs sign-in", tone: "bad" },
  expiring: { label: "Expiring", tone: "warn" },
  limited: { label: "Rate-limited", tone: "warn" },
  ok: { label: "OK", tone: "ok" },
  disabled: { label: "Disabled", tone: "info" },
};

export const healthOf = (health: string): { label: string; tone: Tone } => HEALTH[health] ?? { label: health, tone: "info" };

export const needsSignIn = (account: Account): boolean => account.health === "sign_in" || account.health === "expiring";

/** Providers whose quota windows only appear after the account serves a request. */
export const QUOTA_AFTER_REQUEST: Readonly<Record<string, true>> = {
  claude: true,
  codex: true,
  "google-ai-ultra": true,
  gemini: true,
};

export const WINDOW_NAMES: Readonly<Record<string, string>> = {
  "5h": "5-hour",
  "7d": "Weekly",
  monthly: "Monthly",
  "30d": "Monthly",
  primary: "Primary",
  secondary: "Secondary",
};

export function windowLabel(win: QuotaWindow): string {
  if (win.label) return win.label;
  return (WINDOW_NAMES[win.name] ?? win.name) + (win.weekly && win.name !== "7d" ? " (weekly)" : "");
}

export function accountTitle(account: Pick<Account, "id" | "name" | "provider" | "email" | "label" | "account">): string {
  if (account.provider === "agy-host") return "agy on the hub box (terminal and agy tool)";
  const label = account.label && account.label !== account.provider ? account.label : "";
  return account.email || label || account.account || String(account.name || account.id).replace(/\.json$/, "");
}

export const toneOfUsage = (used: number | null, exhausted: boolean): Tone | "none" =>
  exhausted || (used !== null && used >= 90) ? "bad" : used !== null && used >= 70 ? "warn" : "none";

/** Splits an account's windows into the short (5h) and long (weekly/monthly) columns used by the quota matrix. */
export function splitWindows(account: { readonly quota_windows?: ReadonlyArray<QuotaWindow> | null }): { short: QuotaWindow | undefined; long: QuotaWindow | undefined; other: QuotaWindow[] } {
  const windows = account.quota_windows ?? [];
  // agy reports gemini-5h / gemini-weekly first; on plans without a Gemini 5-hour bucket its
  // third-party 5-hour bucket fills the 5-hour column. Remaining buckets go under "other".
  const short =
    windows.find((w) => w.name === "5h") ??
    windows.find((w) => w.name === "gemini-5h") ??
    windows.find((w) => w.name === "primary" && !w.weekly) ??
    windows.find((w) => w.name.endsWith("-5h"));
  const long =
    windows.find((w) => w.name === "7d") ??
    windows.find((w) => w.name === "gemini-weekly") ??
    windows.find((w) => w.name === "monthly" || w.name === "30d") ??
    windows.find((w) => (w.weekly || w.name === "secondary") && !w.name.startsWith("3p-"));
  const other = windows.filter((w) => w !== short && w !== long);
  return { short, long, other };
}
