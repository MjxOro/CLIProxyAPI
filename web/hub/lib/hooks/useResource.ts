"use client";

import { useCallback, useEffect, useRef, useState } from "react";
import type * as Effect from "effect/Effect";
import * as Result from "effect/Result";
import { run } from "../api/client";
import type { ApiError } from "../api/errors";

export interface Resource<A> {
  readonly data: A | undefined;
  readonly error: ApiError | undefined;
  /** True while a request is in flight (data from the previous request stays available). */
  readonly loading: boolean;
  readonly refresh: () => void;
  /** Epoch ms of the last successful load, 0 before the first one. */
  readonly updatedAt: number;
}

interface Options {
  /** Re-fetch on this interval. */
  readonly pollMs?: number;
  /** Re-fetch when the tab becomes visible again. */
  readonly refreshOnVisible?: boolean;
}

interface State<A> {
  data: A | undefined;
  error: ApiError | undefined;
  loading: boolean;
  updatedAt: number;
}

/**
 * Runs `make()` on mount and whenever `deps` change; stale responses are dropped.
 * Exposes `{data, error, loading, refresh}`.
 */
export function useResource<A>(make: () => Effect.Effect<A, ApiError>, deps: ReadonlyArray<unknown>, options: Options = {}): Resource<A> {
  const { pollMs, refreshOnVisible } = options;
  const makeRef = useRef(make);
  useEffect(() => {
    makeRef.current = make;
  });
  const seq = useRef(0);
  const [state, setState] = useState<State<A>>({ data: undefined, error: undefined, loading: true, updatedAt: 0 });

  const load = useCallback(async () => {
    const id = ++seq.current;
    setState((s) => (s.loading ? s : { ...s, loading: true }));
    const result = await run(makeRef.current());
    if (id !== seq.current) return;
    setState((s) =>
      Result.isSuccess(result)
        ? { data: result.success, error: undefined, loading: false, updatedAt: Date.now() }
        : { ...s, error: result.failure, loading: false },
    );
  }, []);

  useEffect(() => {
    setState({ data: undefined, error: undefined, loading: true, updatedAt: 0 });
    void load();
    const timer = pollMs ? setInterval(() => void load(), pollMs) : undefined;
    const onVisible = () => {
      if (!document.hidden) void load();
    };
    if (refreshOnVisible) document.addEventListener("visibilitychange", onVisible);
    return () => {
      seq.current++;
      clearInterval(timer);
      if (refreshOnVisible) document.removeEventListener("visibilitychange", onVisible);
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [load, pollMs, refreshOnVisible, ...deps]);

  return { ...state, refresh: () => void load() };
}

/** Re-renders every `ms` so relative times stay fresh. */
export function useNow(ms = 5000): number {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const timer = setInterval(() => setNow(Date.now()), ms);
    return () => clearInterval(timer);
  }, [ms]);
  return now;
}
