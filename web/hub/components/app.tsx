"use client";

import dynamic from "next/dynamic";
import { Activity, CreditCard, Gauge, KeyRound, LogOut, Moon, MoreHorizontal, RefreshCw, ShieldAlert, Sun, type LucideIcon } from "lucide-react";
import { useEffect, useState, type ReactNode } from "react";
import { errorMessage } from "@/lib/api/client";
import { useNow } from "@/lib/hooks/useResource";
import { HubProvider, useHub } from "@/lib/hub-context";
import { href, useRoute, type Route } from "@/lib/route";
import { relative } from "@/lib/format";
import { FlowPanel, FlowProvider } from "./flow";
import { LoginCard } from "./login-card";
import { Button, ErrorNote, Skeleton, cx } from "./ui";
import { UpdateBanner } from "./update-banner";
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
  readonly icon: LucideIcon;
}

const NAV: ReadonlyArray<NavItem> = [
  { route: "overview", label: "Overview", icon: Gauge },
  { route: "subscriptions", label: "Accounts", icon: CreditCard },
  { route: "usage", label: "Usage", icon: Activity },
  { route: "keys", label: "Keys", icon: KeyRound },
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
    <Button variant="ghost" onClick={toggle} aria-label={dark ? "Switch to light theme" : "Switch to dark theme"} className="px-2">
      {dark ? <Sun aria-hidden className="size-4" /> : <Moon aria-hidden className="size-4" />}
    </Button>
  );
}

function OverflowMenu({ rejected }: { readonly rejected: number }) {
  const { hasKey, forgetKey } = useHub();
  return (
    <details className="relative">
      <summary
        aria-label="More actions"
        className="inline-flex min-h-9 min-w-9 list-none items-center justify-center rounded-md border border-transparent text-muted transition-colors duration-150 hover:bg-surface-2 hover:text-fg [&::-webkit-details-marker]:hidden"
      >
        <MoreHorizontal aria-hidden className="size-4" />
      </summary>
      <div className="absolute right-0 z-40 mt-1 w-44 rounded-lg border border-line bg-surface p-1 shadow-lg">
        <a
          href={href("rejected")}
          className="flex min-h-9 items-center justify-between rounded-md px-2.5 text-[13px] text-fg hover:bg-surface-2"
        >
          Rejected clients
          {rejected > 0 ? <span className="tnum rounded bg-bad/12 px-1.5 text-[11px] font-semibold text-bad">{rejected}</span> : null}
        </a>
        {hasKey ? (
          <button
            type="button"
            onClick={forgetKey}
            className="flex min-h-9 w-full items-center gap-2 rounded-md px-2.5 text-left text-[13px] text-fg hover:bg-surface-2"
          >
            <LogOut aria-hidden className="size-4" />
            Forget key
          </button>
        ) : null}
      </div>
    </details>
  );
}

function TopBar({ rejected }: { readonly rejected: number }) {
  const { hub } = useHub();
  const route = useRoute();
  const now = useNow();
  return (
    <header className="sticky top-0 z-30 border-b border-line bg-bg/92 backdrop-blur">
      <div className="mx-auto flex h-12 max-w-6xl items-center gap-3 px-4 md:px-6">
        <a href={href("overview")} className="flex shrink-0 items-center gap-2 text-[15px] font-semibold tracking-[-0.01em]">
          <span aria-hidden className="size-2 rounded-full bg-accent" />
          Hub
        </a>
        <nav aria-label="Sections" className="hidden min-w-0 items-center gap-0.5 md:flex">
          {NAV.map(({ route: r, label }) => (
            <a
              key={r}
              href={href(r)}
              aria-current={r === route ? "page" : undefined}
              className={cx(
                "flex min-h-9 items-center rounded-md px-2.5 text-[13px] font-medium transition-colors duration-150",
                r === route ? "bg-surface-2 text-fg" : "text-muted hover:bg-surface-2 hover:text-fg",
              )}
            >
              {label}
            </a>
          ))}
        </nav>
        <div className="ml-auto flex items-center gap-0.5">
          <span className="tnum mr-1 hidden text-[11px] text-muted sm:inline" aria-live="off">
            {hub.updatedAt ? `updated ${relative(new Date(hub.updatedAt).toISOString(), now)}` : "loading…"}
          </span>
          <Button variant="ghost" onClick={hub.refresh} busy={hub.loading} aria-label="Refresh now" className="px-2">
            {hub.loading ? null : <RefreshCw aria-hidden className="size-4" />}
          </Button>
          <ThemeToggle />
          <OverflowMenu rejected={rejected} />
        </div>
      </div>
      <nav aria-label="Sections" className="flex overflow-x-auto border-t border-line px-2 md:hidden">
        {NAV.map(({ route: r, label, icon: Icon }) => (
          <a
            key={r}
            href={href(r)}
            aria-current={r === route ? "page" : undefined}
            className={cx(
              "flex min-h-11 flex-1 items-center justify-center gap-1.5 whitespace-nowrap px-2 text-[13px] font-medium",
              r === route ? "border-b-2 border-accent text-fg" : "border-b-2 border-transparent text-muted",
            )}
          >
            <Icon aria-hidden className="size-4" />
            {label}
          </a>
        ))}
      </nav>
    </header>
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
  // Hidden tabs (Rejected emptied out) fall back to Overview.
  const active: Route = route === "rejected" && rejected === 0 ? "overview" : route;

  if (gate) {
    return (
      <main className="mx-auto max-w-sm px-4 pt-16">
        <UpdateBanner className="mb-4" />
        <LoginCard message={gate.message} />
      </main>
    );
  }

  return (
    <div className="min-h-dvh">
      <TopBar rejected={rejected} />
      <main className="mx-auto max-w-6xl px-4 pb-12 pt-5 md:px-6">
        <UpdateBanner className="mb-4" />
        {hub.error ? (
          <div className="mb-4 grid gap-2 rounded-lg border border-bad/40 bg-surface p-3">
            <ErrorNote>Could not reach the hub: {errorMessage(hub.error)}</ErrorNote>
            {hub.data ? (
              <p className="text-[11px] text-muted">
                Showing data from {hub.data.generatedAt ? relative(hub.data.generatedAt) : "the last refresh"}.
              </p>
            ) : null}
            <div>
              <Button variant="primary" busy={hub.loading} onClick={hub.refresh}>
                Retry
              </Button>
            </div>
          </div>
        ) : null}
        {hub.data ? (
          <FlowProvider>
            <FlowPanel />
            <View route={active} />
          </FlowProvider>
        ) : hub.error ? null : (
          <div className="grid gap-3" aria-busy="true">
            <Skeleton className="h-20" />
            <Skeleton className="h-64" />
          </div>
        )}
      </main>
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
