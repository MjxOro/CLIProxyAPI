"use client";

import { RefreshCw } from "lucide-react";
import { useEffect, useState } from "react";
import * as Result from "effect/Result";
import { run } from "@/lib/api/client";
import { RUNNING_BUILD, deployedBuild } from "@/lib/api/version";
import { Button, cx } from "./ui";

/** How often an open dashboard checks for a newer deploy (plus whenever the tab is shown again). */
const CHECK_EVERY_MS = 60_000;

/** True once the hub serves a different build than the one running in this tab. */
function useUpdateReady(): boolean {
  const [ready, setReady] = useState(false);
  useEffect(() => {
    if (!RUNNING_BUILD || ready) return;
    let cancelled = false;
    const check = async () => {
      const result = await run(deployedBuild);
      // Errors (offline, dev server without version.json) are not news: keep checking quietly.
      if (!cancelled && Result.isSuccess(result) && result.success !== RUNNING_BUILD) setReady(true);
    };
    const onVisible = () => {
      if (document.visibilityState === "visible") void check();
    };
    void check();
    const timer = window.setInterval(check, CHECK_EVERY_MS);
    document.addEventListener("visibilitychange", onVisible);
    return () => {
      cancelled = true;
      window.clearInterval(timer);
      document.removeEventListener("visibilitychange", onVisible);
    };
  }, [ready]);
  return ready;
}

export function UpdateBanner({ className }: { readonly className?: string }) {
  const ready = useUpdateReady();
  if (!ready) return null;
  return (
    <div
      role="status"
      className={cx("flex flex-wrap items-center justify-between gap-3 rounded-xl border border-accent bg-surface px-4 py-3", className)}
    >
      <p className="text-sm">
        <span className="font-semibold">A newer version of the hub dashboard is available.</span>{" "}
        <span className="text-muted">Reload to use it. Finish a sign-in or copy a new API key first: reloading clears them.</span>
      </p>
      <Button variant="primary" onClick={() => window.location.reload()}>
        <RefreshCw aria-hidden className="size-4" />
        Reload
      </Button>
    </div>
  );
}
