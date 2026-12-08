"use client";

import { AgyCard } from "../agy";
import { PageHeading } from "../ui";

export function AgentsView() {
  return (
    <>
      <PageHeading title="Agents on this box" />
      <AgyCard
        title="Antigravity CLI (agy)"
        subtitle="Runs on the hub box. Google's own program signs in and keeps the login; the hub does not serve its models."
      />
    </>
  );
}
