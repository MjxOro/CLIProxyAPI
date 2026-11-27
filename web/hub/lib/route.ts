import { useSyncExternalStore } from "react";

export const ROUTES = ["overview", "usage", "subscriptions", "gemini", "agents", "keys", "rejected"] as const;
export type Route = (typeof ROUTES)[number];

const parse = (): Route => {
  const hash = window.location.hash.replace(/^#/, "");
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
