"use client";

import dynamic from "next/dynamic";
import { Skeleton } from "@/components/ui";

// Recharts is only needed on the Usage route.
const UsageView = dynamic(() => import("@/components/views/usage").then((m) => m.UsageView), {
  ssr: false,
  loading: () => <Skeleton className="h-96" />,
});

export default function HubUsagePage() {
  return <UsageView />;
}
