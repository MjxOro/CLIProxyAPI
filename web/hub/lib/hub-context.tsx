"use client";

import { createContext, useCallback, useContext, useEffect, useMemo, useState, type ReactNode } from "react";
import { clearKey, loadKey, saveKey } from "./api/auth";
import { errorMessage } from "./api/client";
import { fetchHub, type Hub } from "./api/hub";
import { useResource, type Resource } from "./hooks/useResource";

export const REFRESH_MS = 30_000;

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

  // Must be declared before useResource so the stored key is in place for its first request.
  useEffect(() => {
    setHasKey(Boolean(loadKey()));
  }, []);

  const hub = useResource(() => fetchHub, [], { pollMs: REFRESH_MS, refreshOnVisible: true });
  const { error, data, refresh } = hub;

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
