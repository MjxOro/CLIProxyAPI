"use client";

import type { ReactNode } from "react";
import { HubProvider } from "@/lib/hub-context";
import { QueryProvider } from "@/lib/query";
import { DashboardShell } from "./app";

export function HubProviders({ children }: { readonly children: ReactNode }) {
  return (
    <QueryProvider>
      <HubProvider>
        <DashboardShell>{children}</DashboardShell>
      </HubProvider>
    </QueryProvider>
  );
}
