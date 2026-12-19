import type { Metadata } from "next";
import type { ReactNode } from "react";
import { HubProviders } from "@/components/hub-providers";

export const metadata: Metadata = {
  title: "Hub",
  robots: { index: false, follow: false },
};

export default function HubLayout({ children }: { readonly children: ReactNode }) {
  return <HubProviders>{children}</HubProviders>;
}
