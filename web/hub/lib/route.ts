import { usePathname } from "next/navigation";

export const ROUTES = ["overview", "usage", "subscriptions", "keys", "rejected"] as const;
export type Route = (typeof ROUTES)[number];

const ALIASES: Readonly<Record<string, Route>> = {
  gemini: "subscriptions",
  agents: "subscriptions",
};

const PATHS: Readonly<Record<Route, string>> = {
  overview: "/hub/",
  subscriptions: "/hub/subscriptions/",
  usage: "/hub/usage/",
  keys: "/hub/keys/",
  rejected: "/hub/rejected/",
};

const parse = (pathname: string | null | undefined): Route => {
  if (!pathname) return "overview";
  const segments = pathname.split("/").filter(Boolean);
  if (segments[0] !== "hub") return "overview";
  const raw = segments[1] ?? "";
  const route = ALIASES[raw] ?? raw;
  return (ROUTES as ReadonlyArray<string>).includes(route) ? (route as Route) : "overview";
};

export function useRoute(): Route {
  return parse(usePathname());
}

export const href = (route: Route): string => PATHS[route];
