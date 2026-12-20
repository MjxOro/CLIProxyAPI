"use client";

import { useQuery } from "@tanstack/react-query";
import { useMemo, useState } from "react";
import { Bar, BarChart, CartesianGrid, ResponsiveContainer, Tooltip, XAxis, YAxis, type TooltipContentProps } from "recharts";
import { errorMessage } from "@/lib/api/client";
import { isNotFound, type ApiError } from "@/lib/api/errors";
import { fetchHistory, RANGES, type History, type Point, type Range, type Series } from "@/lib/api/history";
import type { CompatProvider } from "@/lib/api/hub";
import { accountTitle } from "@/lib/domain";
import { compact } from "@/lib/format";
import { useHubData } from "@/lib/hub-context";
import { apiQueryFn, queryKeys } from "@/lib/query";
import { Card, Empty, ErrorNote, PageHeading, SectionTitle, Skeleton, cx } from "../ui";

type Group = "accounts" | "machines";
type TokenKind = "io" | "cache" | "all";

const TOKEN_KINDS: ReadonlyArray<{ id: TokenKind; label: string; short: string; pick: (p: Point) => number }> = [
  { id: "io", label: "Input + output", short: "In + out", pick: (p) => p.input + p.output },
  { id: "cache", label: "Cache read + write", short: "Cache", pick: (p) => p.cacheRead + p.cacheWrite },
  { id: "all", label: "All tokens", short: "All", pick: (p) => p.input + p.output + p.cacheRead + p.cacheWrite },
];

const COLORS = 8;
const colorOf = (index: number): string => `var(--c${(index % COLORS) + 1})`;

interface Named {
  readonly key: string;
  readonly name: string;
  readonly color: string;
  readonly series: Series;
}

const hourFormat = new Intl.DateTimeFormat(undefined, { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" });
const hourTick = new Intl.DateTimeFormat(undefined, { hour: "2-digit", minute: "2-digit" });
const hourDayTick = new Intl.DateTimeFormat(undefined, { weekday: "short", day: "numeric", hour: "2-digit" });
const dayFormat = new Intl.DateTimeFormat(undefined, { year: "numeric", month: "short", day: "numeric", timeZone: "UTC" });
const dayTick = new Intl.DateTimeFormat(undefined, { month: "short", day: "numeric", timeZone: "UTC" });

function bucketLabel(history: History, iso: string): string {
  const at = new Date(iso);
  return history.granularity === "day" ? `${dayFormat.format(at)} (UTC day)` : hourFormat.format(at);
}

function tickLabel(history: History, range: Range, iso: string): string {
  const at = new Date(iso);
  if (history.granularity === "day") return dayTick.format(at);
  return range === "24h" ? hourTick.format(at) : hourDayTick.format(at);
}

function Segmented<T extends string>({
  label,
  value,
  options,
  onChange,
}: {
  readonly label: string;
  readonly value: T;
  readonly options: ReadonlyArray<{ readonly id: T; readonly label: string }>;
  readonly onChange: (value: T) => void;
}) {
  return (
    <div role="group" aria-label={label} className="inline-flex max-w-full shrink-0 rounded-md border border-line bg-bg p-0.5">
      {options.map((o) => (
        <button
          key={o.id}
          type="button"
          aria-pressed={o.id === value}
          onClick={() => onChange(o.id)}
          className={cx(
            "min-h-8 min-w-8 rounded px-2.5 text-[12px] font-medium transition-colors duration-150",
            o.id === value ? "bg-surface text-fg" : "text-muted hover:text-fg",
          )}
        >
          {o.label}
        </button>
      ))}
    </div>
  );
}

function ChartTooltip({ active, payload, label, history, unit }: TooltipContentProps & { readonly history: History; readonly unit: string }) {
  if (!active || !payload?.length) return null;
  const rows = payload.filter((p) => Number(p.value) > 0).sort((a, b) => Number(b.value) - Number(a.value));
  const total = rows.reduce((sum, p) => sum + Number(p.value), 0);
  return (
    <div className="max-w-64 rounded-lg border border-line bg-surface p-2 text-xs shadow-lg">
      <div className="mb-1 font-semibold">{bucketLabel(history, String(label))}</div>
      {rows.length === 0 ? <div className="text-muted">No activity</div> : null}
      {rows.map((p) => (
        <div key={String(p.dataKey)} className="flex items-center justify-between gap-3">
          <span className="flex min-w-0 items-center gap-1.5">
            <span aria-hidden className="size-2.5 shrink-0 rounded-sm" style={{ background: p.color }} />
            <span className="truncate">{p.name}</span>
          </span>
          <span className="tabular-nums">{Number(p.value).toLocaleString()}</span>
        </div>
      ))}
      {rows.length > 1 ? (
        <div className="mt-1 flex justify-between border-t border-line pt-1 font-semibold">
          <span>Total {unit}</span>
          <span className="tabular-nums">{total.toLocaleString()}</span>
        </div>
      ) : null}
    </div>
  );
}

function StackedChart({
  title,
  unit,
  history,
  range,
  named,
  pick,
}: {
  readonly title: string;
  readonly unit: string;
  readonly history: History;
  readonly range: Range;
  readonly named: ReadonlyArray<Named>;
  readonly pick: (p: Point) => number;
}) {
  const data = useMemo(
    () =>
      history.buckets.map((t, i) => {
        const row: Record<string, string | number> = { t };
        for (const n of named) {
          const p = n.series.points[i];
          row[n.key] = p ? pick(p) : 0;
        }
        return row;
      }),
    [history, named, pick],
  );
  return (
    <Card>
      <h3 className="mb-2 font-semibold">{title}</h3>
      <div role="img" aria-label={`${title} over time, stacked by series. The table below has the same numbers.`} className="h-64 w-full">
        <ResponsiveContainer width="100%" height="100%">
          <BarChart data={data} margin={{ top: 4, right: 4, bottom: 0, left: 0 }} barCategoryGap={1}>
            <CartesianGrid vertical={false} stroke="var(--line)" />
            <XAxis dataKey="t" tickFormatter={(v: string) => tickLabel(history, range, v)} minTickGap={28} tick={{ fill: "var(--muted)", fontSize: 12 }} stroke="var(--line)" />
            <YAxis width={44} tickFormatter={(v: number) => compact(v)} tick={{ fill: "var(--muted)", fontSize: 12 }} stroke="var(--line)" />
            <Tooltip content={(props) => <ChartTooltip {...props} history={history} unit={unit} />} cursor={{ fill: "var(--surface-2)" }} isAnimationActive={false} />
            {named.map((n) => (
              <Bar key={n.key} dataKey={n.key} name={n.name} stackId="s" fill={n.color} isAnimationActive={false} />
            ))}
          </BarChart>
        </ResponsiveContainer>
      </div>
    </Card>
  );
}

function sum(series: Series): Point {
  const t = { requests: 0, failures: 0, input: 0, output: 0, cacheRead: 0, cacheWrite: 0 };
  for (const p of series.points) {
    t.requests += p.requests;
    t.failures += p.failures;
    t.input += p.input;
    t.output += p.output;
    t.cacheRead += p.cacheRead;
    t.cacheWrite += p.cacheWrite;
  }
  return t;
}

const th = "px-3 py-2 text-left text-[11px] font-semibold uppercase tracking-[0.08em] text-muted";
const num = "tnum px-3 py-2 text-right";

function Tables({ history, range, named, kind }: { readonly history: History; readonly range: Range; readonly named: ReadonlyArray<Named>; readonly kind: (typeof TOKEN_KINDS)[number] }) {
  return (
    <>
      <h2 className="mb-2 mt-6 text-[11px] font-semibold uppercase tracking-[0.08em] text-muted">Totals in range</h2>
      <div className="overflow-x-auto rounded-lg border border-line bg-surface">
        <table className="w-full min-w-[34rem] border-collapse text-sm">
          <caption className="sr-only">Totals per series for the selected range</caption>
          <thead className="border-b border-line bg-surface-2">
            <tr>
              <th scope="col" className={th}>Series</th>
              <th scope="col" className={cx(th, "text-right")}>Requests</th>
              <th scope="col" className={cx(th, "text-right")}>Failed</th>
              <th scope="col" className={cx(th, "text-right")}>Input</th>
              <th scope="col" className={cx(th, "text-right")}>Output</th>
              <th scope="col" className={cx(th, "text-right")}>Cache read</th>
              <th scope="col" className={cx(th, "text-right")}>Cache write</th>
            </tr>
          </thead>
          <tbody className="divide-y divide-line">
            {named.map((n) => {
              const t = sum(n.series);
              return (
                <tr key={n.key}>
                  <th scope="row" className="min-w-44 px-3 py-2 text-left font-medium">
                    <span className="flex items-center gap-2">
                      <span aria-hidden className="size-2.5 shrink-0 rounded-sm" style={{ background: n.color }} />
                      <span className="break-all">{n.name}</span>
                    </span>
                  </th>
                  <td className={num}>{t.requests.toLocaleString()}</td>
                  <td className={num}>{t.failures.toLocaleString()}</td>
                  <td className={num}>{compact(t.input)}</td>
                  <td className={num}>{compact(t.output)}</td>
                  <td className={num}>{compact(t.cacheRead)}</td>
                  <td className={num}>{compact(t.cacheWrite)}</td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>

      <details className="mt-3 rounded-lg border border-line bg-surface">
        <summary className="flex min-h-11 items-center px-4 text-sm font-semibold">
          Data by {history.granularity === "day" ? "UTC day" : "hour"} ({range})
        </summary>
        <div className="max-h-96 overflow-auto border-t border-line">
          <table className="w-full min-w-[22rem] border-collapse text-sm">
            <caption className="sr-only">Requests and {kind.label.toLowerCase()} tokens per bucket</caption>
            <thead className="sticky top-0 bg-surface-2">
              <tr>
                <th scope="col" className={th}>{history.granularity === "day" ? "Day (UTC)" : "Hour (local)"}</th>
                <th scope="col" className={cx(th, "text-right")}>Requests</th>
                <th scope="col" className={cx(th, "text-right")}>{kind.label}</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-line">
              {history.buckets
                .map((b, i) => {
                  let requests = 0;
                  let tokens = 0;
                  for (const n of named) {
                    const p = n.series.points[i];
                    if (p) {
                      requests += p.requests;
                      tokens += kind.pick(p);
                    }
                  }
                  return { b, requests, tokens };
                })
                .reverse()
                .map(({ b, requests, tokens }) => (
                  <tr key={b}>
                    <th scope="row" className="px-3 py-1.5 text-left font-normal">{bucketLabel(history, b)}</th>
                    <td className={num}>{requests.toLocaleString()}</td>
                    <td className={num}>{tokens.toLocaleString()}</td>
                  </tr>
                ))}
            </tbody>
          </table>
        </div>
      </details>
    </>
  );
}

function compatProviderDisplayName(provider: CompatProvider): string {
  if (provider.id.toLowerCase() === "opengateway" || provider.name.toLowerCase() === "opengateway") return "OpenGateway";
  return provider.name;
}

function formatCompatSeriesName(id: string, multipleOpenGateway = false): string {
  if (id.startsWith("openai-compatibility:agy:")) return "Google (agy)";
  if (id.startsWith("openai-compatibility:")) {
    const rest = id.slice("openai-compatibility:".length);
    const colon = rest.indexOf(":");
    if (colon > 0) {
      const name = rest.slice(0, colon);
      const short = rest.slice(colon + 1, colon + 7);
      const suffix = short ? ` (${short})` : "";
      switch (name.toLowerCase()) {
        case "fireworks":
        case "fireworks-nexus":
          return `Fireworks Nexus${suffix}`;
        case "stencil":
          return `OMP Pass${suffix}`;
        case "opengateway":
          return multipleOpenGateway && short ? `OpenGateway (${short})` : "OpenGateway";
        case "vercel":
          return `Vercel AI Gateway${suffix}`;
        default:
          return `${name}${suffix}`;
      }
    }
  }
  if (id.startsWith("meta:apikey:")) {
    const short = id.slice("meta:apikey:".length, "meta:apikey:".length + 6);
    return short ? `Meta API key (${short})` : "Meta API key";
  }
  if (id.startsWith("gemini:apikey:")) {
    const short = id.slice("gemini:apikey:".length, "gemini:apikey:".length + 6);
    return short ? `Gemini API key (${short})` : "Gemini API key";
  }
  return id;
}

export function UsageView() {
  const hub = useHubData();
  const [range, setRange] = useState<Range>("7d");
  const [group, setGroup] = useState<Group>("accounts");
  const [kindId, setKindId] = useState<TokenKind>("io");
  const history = useQuery<History, ApiError>({
    queryKey: queryKeys.history(range),
    queryFn: () => apiQueryFn(fetchHistory(range)),
    refetchInterval: 60_000,
  });
  const kind = TOKEN_KINDS.find((k) => k.id === kindId) ?? TOKEN_KINDS[0]!;

  const named = useMemo<ReadonlyArray<Named>>(() => {
    const data = history.data;
    if (!data) return [];
    const names = new Map<string, string>();
    if (group === "accounts") {
      for (const a of hub.accounts) names.set(a.id, accountTitle(a));
      for (const k of hub.fireworksKeys) if (k.auth_id) names.set(k.auth_id, `Fireworks Nexus (${k.hint})`);
      for (const k of hub.stencilKeys) if (k.auth_id) names.set(k.auth_id, `OMP Pass (${k.hint})`);
      for (const k of hub.vercelKeys) if (k.auth_id) names.set(k.auth_id, `Vercel (${k.hint})`);
      for (const k of hub.metaKeys) if (k.auth_id) names.set(k.auth_id, `Meta (${k.hint})`);
      for (const k of hub.geminiKeys) if (k.auth_id) names.set(k.auth_id, `Gemini (${k.hint})`);
      for (const p of hub.compatProviders) {
        const label = compatProviderDisplayName(p);
        for (const aid of p.auth_ids ?? []) names.set(aid, label);
      }
    } else {
      for (const m of hub.machines) names.set(m.id, m.key);
    }
    const openGatewaySeriesCount = data[group].filter((s) => s.id.startsWith("openai-compatibility:opengateway:")).length;
    // Unknown ids (removed accounts or keys) fall back to friendly formatting or the raw id.
    return data[group].map((series, i) => ({
      key: `s${i}`,
      name: names.get(series.id) ?? (group === "accounts" ? formatCompatSeriesName(series.id, openGatewaySeriesCount > 1) : series.id),
      color: colorOf(i),
      series,
    }));
  }, [
    history.data,
    group,
    hub.accounts,
    hub.machines,
    hub.fireworksKeys,
    hub.stencilKeys,
    hub.vercelKeys,
    hub.metaKeys,
    hub.geminiKeys,
    hub.compatProviders,
  ]);

  const data = history.data;
  const hasActivity = named.some((n) => n.series.points.some((p) => p.requests > 0 || p.input + p.output + p.cacheRead + p.cacheWrite > 0));
  // Keep the chart readable: top 5 series by requests, everything else folded into "Other".
  const ranked = useMemo(() => {
    const score = (n: Named) => n.series.points.reduce((s, p) => s + p.requests, 0);
    const sorted = [...named].sort((a, b) => score(b) - score(a));
    if (sorted.length <= 6) return sorted;
    const top = sorted.slice(0, 5);
    const rest = sorted.slice(5);
    const other: Named = {
      key: "other",
      name: `Other (${rest.length})`,
      color: "var(--muted)",
      series: {
        id: "other",
        points: rest[0]!.series.points.map((p, i) => ({
          requests: rest.reduce((s, n) => s + (n.series.points[i]?.requests ?? 0), 0),
          failures: rest.reduce((s, n) => s + (n.series.points[i]?.failures ?? 0), 0),
          input: rest.reduce((s, n) => s + (n.series.points[i]?.input ?? 0), 0),
          output: rest.reduce((s, n) => s + (n.series.points[i]?.output ?? 0), 0),
          cacheRead: rest.reduce((s, n) => s + (n.series.points[i]?.cacheRead ?? 0), 0),
          cacheWrite: rest.reduce((s, n) => s + (n.series.points[i]?.cacheWrite ?? 0), 0),
        })),
      },
    };
    return [...top, other];
  }, [named]);

  let body;
  if (isNotFound(history.error ?? undefined)) {
    body = <Empty title="Usage history is not available yet">This hub does not serve usage history yet. Totals since tracking started are on the Overview and Subscriptions tabs.</Empty>;
  } else if (history.error && !data) {
    body = <ErrorNote>Could not load usage history: {errorMessage(history.error)}</ErrorNote>;
  } else if (!data) {
    body = (
      <div className="grid gap-3" aria-busy="true">
        <Skeleton className="h-72" />
        <Skeleton className="h-72" />
      </div>
    );
  } else if (named.length === 0 || !hasActivity) {
    body = <Empty title="No activity in this range">{group === "accounts" ? "No account served a request" : "No API key made a request"} in the last {range}.</Empty>;
  } else {
    body = (
      <>
        <div className="mb-3 flex flex-wrap gap-x-4 gap-y-1" aria-label="Legend">
          {ranked.map((n) => (
            <span key={n.key} className="flex min-w-0 items-center gap-1.5 text-[12px]">
              <span aria-hidden className="size-2 shrink-0 rounded-full" style={{ background: n.color }} />
              <span className="truncate">{n.name}</span>
            </span>
          ))}
        </div>
        <div className="grid gap-3 2xl:grid-cols-2">
          <StackedChart title="Requests" unit="requests" history={data} range={range} named={ranked} pick={(p) => p.requests} />
          <StackedChart title={`Tokens (${kind.label.toLowerCase()})`} unit="tokens" history={data} range={range} named={ranked} pick={kind.pick} />
        </div>
        <Tables history={data} range={range} named={ranked} kind={kind} />
      </>
    );
  }

  return (
    <>
      <PageHeading title="Usage" />
      <div className="mb-3 flex flex-wrap items-center gap-2">
        <Segmented label="Range" value={range} options={RANGES.map((r) => ({ id: r, label: r }))} onChange={setRange} />
        <Segmented<Group>
          label="Group by"
          value={group}
          options={[
            { id: "accounts", label: "By account" },
            { id: "machines", label: "By machine" },
          ]}
          onChange={setGroup}
        />
        <Segmented<TokenKind> label="Token kind" value={kindId} options={TOKEN_KINDS.map((k) => ({ id: k.id, label: k.short }))} onChange={setKindId} />
      </div>
      {body}
    </>
  );
}
