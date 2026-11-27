"use client";

import { useNow } from "@/lib/hooks/useResource";
import { useHubData } from "@/lib/hub-context";
import { local, relative } from "@/lib/format";
import { Card, PageHeading } from "../ui";

export function RejectedView() {
  const hub = useHubData();
  const now = useNow(15_000);
  return (
    <>
      <PageHeading title="Rejected clients" />
      <div className="grid gap-3">
        {hub.rejected.map((entry) => (
          <Card key={`${entry.ip}-${entry.user_agent ?? ""}`}>
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="break-all font-semibold">{entry.ip}</div>
              <span className="text-sm text-muted" title={local(entry.last_seen)}>
                {entry.attempts ?? 0} attempts · {relative(entry.last_seen, now)}
              </span>
            </div>
            {entry.user_agent ? <div className="mt-1 break-all text-sm text-muted">{entry.user_agent}</div> : null}
          </Card>
        ))}
      </div>
    </>
  );
}
