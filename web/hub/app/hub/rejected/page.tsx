"use client";

import { OverviewView } from "@/components/views/overview";
import { RejectedView } from "@/components/views/rejected";
import { useHub } from "@/lib/hub-context";

export default function HubRejectedPage() {
  const { hub } = useHub();
  // Hidden tabs (Rejected emptied out) fall back to Overview.
  return hub.data && hub.data.rejected.length > 0 ? <RejectedView /> : <OverviewView />;
}
