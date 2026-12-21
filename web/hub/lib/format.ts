/** Compact count: 1.2k, 3.4M, 1.0B. Negative and non-finite values render as 0. */
export function compact(n: number | null | undefined): string {
  const raw = Number(n);
  const v = Number.isFinite(raw) && raw > 0 ? raw : 0;
  if (v >= 1e9) return `${(v / 1e9).toFixed(1)}B`;
  if (v >= 1e6) return `${(v / 1e6).toFixed(1)}M`;
  if (v >= 1e3) return `${(v / 1e3).toFixed(1)}k`;
  return String(v);
}

const valid = (when: string | null | undefined): Date | undefined => {
  if (!when) return undefined;
  const at = new Date(when);
  // Go's zero time (0001-01-01) means "never".
  return Number.isFinite(at.getTime()) && at.getFullYear() >= 2000 ? at : undefined;
};

export const isSet = (when: string | null | undefined): boolean => valid(when) !== undefined;

/** "in 2h 10m", "5m ago", "now", "never". */
export function relative(when: string | null | undefined, now: number = Date.now()): string {
  const at = valid(when);
  if (!at) return "never";
  const ms = at.getTime() - now;
  const minutes = Math.round(Math.abs(ms) / 60000);
  if (minutes < 1) return "now";
  let text: string;
  if (minutes < 60) text = `${minutes}m`;
  else if (minutes < 48 * 60) text = `${Math.floor(minutes / 60)}h ${minutes % 60}m`;
  else text = `${Math.floor(minutes / 1440)}d ${Math.floor((minutes % 1440) / 60)}h`;
  return ms > 0 ? `in ${text}` : `${text} ago`;
}

const localFormat = new Intl.DateTimeFormat(undefined, {
  month: "short",
  day: "numeric",
  hour: "2-digit",
  minute: "2-digit",
});

/** Absolute time in the viewer's timezone, e.g. "Nov 27, 21:30". */
export function local(when: string | null | undefined): string {
  const at = valid(when);
  return at ? localFormat.format(at) : "never";
}

const utcDateFormat = new Intl.DateTimeFormat("en-US", {
  month: "short",
  day: "numeric",
  timeZone: "UTC",
});

/** UTC calendar date, e.g. "Jan 20" for plan reset dates. */
export function utcDate(when: string | null | undefined): string {
  const at = valid(when);
  return at ? utcDateFormat.format(at) : "never";
}

export const percent = (part: number, whole: number): string => (whole > 0 ? `${Math.round((100 * part) / whole)}%` : "–");
