import { useSyncExternalStore } from "react";

export const ROUTES = ["overview", "usage", "subscriptions", "keys", "rejected"] as const;
export type Route = (typeof ROUTES)[number];

const ALIASES: Readonly<Record<string, Route>> = {
  gemini: "subscriptions",
  agents: "subscriptions",
};

const parse = (): Route => {
  const raw = window.location.hash.replace(/^#/, "");
  const hash = ALIASES[raw] ?? raw;
  return (ROUTES as ReadonlyArray<string>).includes(hash) ? (hash as Route) : "overview";
};

const subscribe = (notify: () => void) => {
  window.addEventListener("hashchange", notify);
  return () => window.removeEventListener("hashchange", notify);
};

export function useRoute(): Route {
  return useSyncExternalStore(subscribe, parse, () => "overview");
}

export const href = (route: Route): string => `#${route}`;
