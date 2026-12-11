"use client";

import { AgyCard } from "../agy";
import { PageHeading } from "../ui";

export function AgentsView() {
  return (
    <>
      <PageHeading title="Agents on this box" />
      <AgyCard
        title="Antigravity CLI (agy)"
        subtitle="The agy your terminal and agents use on the hub box. The hub's Gemini models sign in separately under Subscriptions → Google Antigravity (Gemini)."
      />
    </>
  );
}
