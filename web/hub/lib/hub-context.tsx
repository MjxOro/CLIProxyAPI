"use client";

import { useQuery, useQueryClient } from "@tanstack/react-query";
import { createContext, useCallback, useContext, useEffect, useMemo, useState, type ReactNode } from "react";
import { clearKey, loadKey, saveKey } from "./api/auth";
import { errorMessage } from "./api/client";
import type { ApiError } from "./api/errors";
import { fetchHub, type Hub } from "./api/hub";
import { apiQueryFn, queryKeys } from "./query";

export const REFRESH_MS = 30_000;

export interface Resource<A> {
  readonly data: A | undefined;
  readonly error: ApiError | undefined;
  /** True while a request is in flight (data from the previous request stays available). */
  readonly loading: boolean;
  readonly refresh: () => void;
  /** Epoch ms of the last successful load, 0 before the first one. */
  readonly updatedAt: number;
}

interface HubContext {
  readonly hub: Resource<Hub>;
  readonly hasKey: boolean;
  /** Set when the hub answered 401/403: the key form must be shown. Holds the message to show with it. */
  readonly gate: { readonly message: string } | undefined;
  readonly submitKey: (key: string, remember: boolean) => void;
  readonly forgetKey: () => void;
}

const Context = createContext<HubContext | undefined>(undefined);

export function HubProvider({ children }: { readonly children: ReactNode }) {
  const [hasKey, setHasKey] = useState(false);
  const [gate, setGate] = useState<{ message: string } | undefined>(undefined);
  const queryClient = useQueryClient();

  // Must be declared before useQuery so the stored key is in place for its first request.
  useEffect(() => {
    setHasKey(Boolean(loadKey()));
  }, []);

  const query = useQuery<Hub, ApiError>({
    queryKey: queryKeys.hub,
    queryFn: () => apiQueryFn(fetchHub),
    refetchInterval: REFRESH_MS,
    refetchOnWindowFocus: true,
  });
  const { error, data } = query;

  const refresh = useCallback(() => {
    void queryClient.invalidateQueries({ queryKey: queryKeys.hub });
  }, [queryClient]);

  useEffect(() => {
    if (error?._tag === "Unauthorized") {
      const hadKey = hasKey;
      clearKey();
      setHasKey(false);
      const message = errorMessage(error);
      setGate({ message: hadKey || message.startsWith("remote management disabled") ? message : "" });
    } else if (error) {
      setGate(undefined);
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [error]);

  useEffect(() => {
    if (data) setGate(undefined);
  }, [data]);

  const submitKey = useCallback(
    (key: string, remember: boolean) => {
      saveKey(key, remember);
      setHasKey(true);
      refresh();
    },
    [refresh],
  );

  const forgetKey = useCallback(() => {
    clearKey();
    setHasKey(false);
    refresh();
  }, [refresh]);

  const hub = useMemo<Resource<Hub>>(
    () => ({
      data,
      error: error ?? undefined,
      loading: query.isFetching,
      refresh,
      updatedAt: query.dataUpdatedAt,
    }),
    [data, error, query.isFetching, query.dataUpdatedAt, refresh],
  );

  const value = useMemo(() => ({ hub, hasKey, gate, submitKey, forgetKey }), [hub, hasKey, gate, submitKey, forgetKey]);
  return <Context value={value}>{children}</Context>;
}

export function useHub(): HubContext {
  const value = useContext(Context);
  if (!value) throw new Error("useHub outside HubProvider");
  return value;
}

/** The hub snapshot for views that only render once it has loaded. */
export function useHubData(): Hub {
  const { hub } = useHub();
  if (!hub.data) throw new Error("hub data not loaded");
  return hub.data;
}
