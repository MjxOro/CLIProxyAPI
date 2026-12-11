import * as Effect from "effect/Effect";
import * as Schema from "effect/Schema";
import { list, opt, request } from "./client";

export type Range = "24h" | "7d" | "30d" | "90d";
export const RANGES: ReadonlyArray<Range> = ["24h", "7d", "30d", "90d"];

const PointSchema = Schema.Struct({
  requests: opt(Schema.Number),
  failures: opt(Schema.Number),
  input_tokens: opt(Schema.Number),
  output_tokens: opt(Schema.Number),
  cache_read_tokens: opt(Schema.Number),
  cache_write_tokens: opt(Schema.Number),
});

const SeriesSchema = Schema.Struct({ id: Schema.String, points: list(PointSchema) });

const HistorySchema = Schema.Struct({
  range: opt(Schema.String),
  granularity: opt(Schema.String),
  buckets: list(Schema.String),
  accounts: list(SeriesSchema),
  machines: list(SeriesSchema),
});

export interface Point {
  readonly requests: number;
  readonly failures: number;
  readonly input: number;
  readonly output: number;
  readonly cacheRead: number;
  readonly cacheWrite: number;
}
export interface Series {
  readonly id: string;
  readonly points: ReadonlyArray<Point>; // points[i] belongs to buckets[i]
}
export interface History {
  readonly granularity: "hour" | "day";
  readonly buckets: ReadonlyArray<string>;
  readonly accounts: ReadonlyArray<Series>;
  readonly machines: ReadonlyArray<Series>;
}

const ZERO: Point = { requests: 0, failures: 0, input: 0, output: 0, cacheRead: 0, cacheWrite: 0 };

const normalizeSeries = (
  series: ReadonlyArray<Schema.Schema.Type<typeof SeriesSchema>> | null | undefined,
  buckets: number,
): ReadonlyArray<Series> =>
  (series ?? []).map((entry) => {
    const raw = entry.points ?? [];
    const points: Point[] = [];
    for (let i = 0; i < buckets; i++) {
      const p = raw[i];
      points.push(
        p
          ? {
              requests: p.requests ?? 0,
              failures: p.failures ?? 0,
              input: p.input_tokens ?? 0,
              output: p.output_tokens ?? 0,
              cacheRead: p.cache_read_tokens ?? 0,
              cacheWrite: p.cache_write_tokens ?? 0,
            }
          : ZERO,
      );
    }
    return { id: entry.id, points };
  });

/** Fails with HttpError(404) until the hub exposes the history endpoint. */
export const fetchHistory = (range: Range) =>
  request("GET", `/observability/hub/history?range=${range}`, HistorySchema).pipe(
    Effect.map((history): History => {
      const buckets = history.buckets ?? [];
      return {
        granularity: history.granularity === "day" ? "day" : "hour",
        buckets,
        accounts: normalizeSeries(history.accounts, buckets.length),
        machines: normalizeSeries(history.machines, buckets.length),
      };
    }),
  );
