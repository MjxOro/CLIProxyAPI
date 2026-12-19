import type { Metadata, Viewport } from "next";
import type { ReactNode } from "react";
import "./globals.css";

export const metadata: Metadata = {
  title: {
    default: "CLIProxyAPI Hub",
    template: "%s · CLIProxyAPI Hub",
  },
  description:
    "One endpoint for Claude, Codex, Gemini, OpenCode and agents: subscription routing, per-machine API keys, and a usage and quota dashboard for your self-hosted CLIProxyAPI hub.",
};

export const viewport: Viewport = {
  width: "device-width",
  initialScale: 1,
  viewportFit: "cover",
  colorScheme: "light dark",
};

// Applies a stored theme choice before first paint so the page never flashes the wrong palette.
const themeScript = `try{var t=localStorage.getItem("cpa-hub-theme");if(t==="light"||t==="dark")document.documentElement.dataset.theme=t}catch(e){}`;

export default function RootLayout({ children }: { readonly children: ReactNode }) {
  return (
    <html lang="en" suppressHydrationWarning>
      <head>
        <script dangerouslySetInnerHTML={{ __html: themeScript }} />
      </head>
      <body>{children}</body>
    </html>
  );
}
