"use client";

import dynamic from "next/dynamic";
import { Activity, Bot, CreditCard, Gauge, KeyRound, LogOut, Moon, RefreshCw, ShieldAlert, Sparkles, Sun, type LucideIcon } from "lucide-react";
import { useEffect, useState, type ReactNode } from "react";
import { errorMessage } from "@/lib/api/client";
import { useNow } from "@/lib/hooks/useResource";
import { HubProvider, useHub } from "@/lib/hub-context";
import { href, useRoute, type Route } from "@/lib/route";
import { relative } from "@/lib/format";
import { FlowPanel, FlowProvider } from "./flow";
import { LoginCard } from "./login-card";
import { Button, ErrorNote, Skeleton, cx } from "./ui";
import { AgentsView } from "./views/agents";
import { GeminiView } from "./views/gemini";
import { KeysView } from "./views/keys";
import { OverviewView } from "./views/overview";
import { RejectedView } from "./views/rejected";
import { SubscriptionsView } from "./views/subscriptions";

// Recharts is only needed on the Usage tab.
const UsageView = dynamic(() => import("./views/usage").then((m) => m.UsageView), {
  ssr: false,
  loading: () => <Skeleton className="h-96" />,
});

interface NavItem {
  readonly route: Route;
  readonly label: string;
  readonly short: string;
  readonly icon: LucideIcon;
}

const NAV: ReadonlyArray<NavItem> = [
  { route: "overview", label: "Overview", short: "Overview", icon: Gauge },
  { route: "usage", label: "Usage", short: "Usage", icon: Activity },
  { route: "subscriptions", label: "Subscriptions", short: "Accounts", icon: CreditCard },
  { route: "gemini", label: "Gemini keys", short: "Gemini", icon: Sparkles },
  { route: "agents", label: "Agents", short: "Agents", icon: Bot },
  { route: "keys", label: "API keys", short: "Keys", icon: KeyRound },
  { route: "rejected", label: "Rejected clients", short: "Rejected", icon: ShieldAlert },
];

function ThemeToggle() {
  const [dark, setDark] = useState(false);
  useEffect(() => {
    const explicit = document.documentElement.dataset.theme;
    setDark(explicit ? explicit === "dark" : window.matchMedia("(prefers-color-scheme: dark)").matches);
  }, []);
  const toggle = () => {
    const next = dark ? "light" : "dark";
    document.documentElement.dataset.theme = next;
    try {
      localStorage.setItem("cpa-hub-theme", next);
    } catch {
      /* storage blocked: the choice lasts for this page only */
    }
    setDark(!dark);
  };
  return (
    <Button onClick={toggle} aria-label={dark ? "Switch to light theme" : "Switch to dark theme"} className="px-3">
      {dark ? <Sun aria-hidden className="size-4" /> : <Moon aria-hidden className="size-4" />}
    </Button>
  );
}

function Header() {
  const { hub, hasKey, forgetKey } = useHub();
  const now = useNow();
  return (
    <header className="sticky top-0 z-20 flex items-center justify-between gap-2 border-b border-line bg-bg/90 px-4 py-2 backdrop-blur md:px-6">
      <div className="flex items-center gap-2 md:hidden">
        <span className="text-lg font-semibold">Hub</span>
      </div>
      <div className="ml-auto flex items-center gap-2">
        <span className="text-sm text-muted" aria-live="off">
          {hub.updatedAt ? `updated ${relative(new Date(hub.updatedAt).toISOString(), now)}` : "loading…"}
        </span>
        <Button onClick={hub.refresh} busy={hub.loading} aria-label="Refresh now" className="px-3">
          {hub.loading ? null : <RefreshCw aria-hidden className="size-4" />}
        </Button>
        <ThemeToggle />
        {hasKey ? (
          <Button onClick={forgetKey} aria-label="Forget key" className="px-3 sm:px-4">
            <LogOut aria-hidden className="size-4" />
            <span className="hidden sm:inline">Forget key</span>
          </Button>
        ) : null}
      </div>
    </header>
  );
}

function Nav({ items, route }: { readonly items: ReadonlyArray<NavItem>; readonly route: Route }) {
  return (
    <>
      <nav aria-label="Sections" className="sticky top-0 hidden h-dvh w-56 shrink-0 flex-col gap-1 border-r border-line bg-surface p-3 md:flex">
        <div className="mb-3 px-3 pt-2 text-lg font-semibold">Hub</div>
        {items.map(({ route: r, label, icon: Icon }) => (
          <a
            key={r}
            href={href(r)}
            aria-current={r === route ? "page" : undefined}
            className={cx(
              "flex min-h-11 items-center gap-3 rounded-lg px-3 text-sm font-medium transition-colors duration-200",
              r === route ? "bg-surface-2 text-fg" : "text-muted hover:bg-surface-2 hover:text-fg",
            )}
          >
            <Icon aria-hidden className="size-4" />
            {label}
          </a>
        ))}
      </nav>
      <nav
        aria-label="Sections"
        className="fixed inset-x-0 bottom-0 z-30 flex border-t border-line bg-surface pb-[env(safe-area-inset-bottom)] md:hidden"
      >
        {items.map(({ route: r, short, icon: Icon }) => (
          <a
            key={r}
            href={href(r)}
            aria-current={r === route ? "page" : undefined}
            className={cx(
              "flex min-h-14 min-w-0 flex-1 flex-col items-center justify-center gap-0.5 px-0.5 text-[11px] font-medium transition-colors duration-200",
              r === route ? "text-fg" : "text-muted",
            )}
          >
            <Icon aria-hidden className={cx("size-5", r === route && "text-accent")} />
            <span className="max-w-full truncate">{short}</span>
          </a>
        ))}
      </nav>
    </>
  );
}

function View({ route }: { readonly route: Route }): ReactNode {
  switch (route) {
    case "overview":
      return <OverviewView />;
    case "usage":
      return <UsageView />;
    case "subscriptions":
      return <SubscriptionsView />;
    case "gemini":
      return <GeminiView />;
    case "agents":
      return <AgentsView />;
    case "keys":
      return <KeysView />;
    case "rejected":
      return <RejectedView />;
  }
}

function Dashboard() {
  const { hub, gate } = useHub();
  const route = useRoute();
  const rejected = hub.data?.rejected.length ?? 0;
  const items = NAV.filter((item) => item.route !== "rejected" || rejected > 0);
  // A hidden tab (Rejected emptied out) falls back to Overview.
  const active = items.some((i) => i.route === route) ? route : "overview";

  if (gate) {
    return (
      <main className="mx-auto max-w-md p-4 pt-16">
        <LoginCard message={gate.message} />
      </main>
    );
  }

  return (
    <div className="flex min-h-dvh">
      <Nav items={items} route={active} />
      <div className="min-w-0 flex-1">
        <Header />
        <main className="mx-auto max-w-6xl px-4 pb-28 pt-5 md:px-6 md:pb-10">
          {hub.error ? (
            <div className="mb-4">
              <ErrorNote>Could not reach the hub: {errorMessage(hub.error)}</ErrorNote>
            </div>
          ) : null}
          {hub.data ? (
            <FlowProvider>
              <FlowPanel />
              <View route={active} />
            </FlowProvider>
          ) : hub.error ? null : (
            <div className="grid gap-3" aria-busy="true">
              <Skeleton className="h-24" />
              <Skeleton className="h-64" />
            </div>
          )}
        </main>
      </div>
    </div>
  );
}

export function App() {
  return (
    <HubProvider>
      <Dashboard />
    </HubProvider>
  );
}
