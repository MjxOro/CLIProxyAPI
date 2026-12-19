import Link from "next/link";

const providers = [
  { name: "Claude", detail: "Claude Code and Claude subscriptions through one endpoint." },
  { name: "Codex", detail: "Codex CLI and ChatGPT plans routed through the hub." },
  { name: "Gemini", detail: "Google Antigravity, Gemini API keys and Google plans." },
  { name: "OpenCode", detail: "Any OpenAI-compatible client pointed at the same base URL." },
  { name: "Agents", detail: "Local agents and host CLIs share the same credentials and quota." },
];

const features = [
  {
    title: "One endpoint",
    body: "Every CLI and agent points at a single base URL. Route Claude, Codex, Gemini, OpenCode and custom OpenAI-compatible clients without juggling separate proxies or config files.",
  },
  {
    title: "Subscription routing",
    body: "Bring subscription plans and pay-per-token keys together. The hub tracks health, cooldowns and quota windows across accounts and rotates to a healthy credential.",
  },
  {
    title: "Per-machine API keys",
    body: "Issue one key per laptop, build server or agent. See which machine made each request and revoke a single key without disturbing everything else.",
  },
  {
    title: "Usage and quota dashboard",
    body: "Requests, failures, token throughput, cache savings and API-equivalent cost in one view. Compare accounts and machines over 24 hours or up to 90 days.",
  },
];

const curlSnippet = `export ANTHROPIC_BASE_URL="https://cliproxy.example.com"
export ANTHROPIC_API_KEY="your-machine-key"

curl "$ANTHROPIC_BASE_URL/v1/messages" \\
  -H "x-api-key: $ANTHROPIC_API_KEY" \\
  -H "anthropic-version: 2023-06-01" \\
  -H "content-type: application/json" \\
  -d '{"model":"claude-sonnet-4-5","max_tokens":256,"messages":[{"role":"user","content":"Hello"}]}'`;

export default function Page() {
  return (
    <div className="min-h-dvh bg-bg font-sans text-fg">
      <header className="border-b border-line bg-bg/92 backdrop-blur">
        <div className="mx-auto flex h-14 max-w-6xl items-center justify-between gap-4 px-4 md:px-6">
          <Link href="/" className="flex items-center gap-2 text-[15px] font-semibold tracking-[-0.01em]">
            <span aria-hidden className="size-2 rounded-full bg-accent" />
            CLIProxyAPI Hub
          </Link>
          <nav aria-label="Primary" className="flex items-center gap-3">
            <a href="#features" className="hidden min-h-9 items-center text-[13px] font-medium text-muted hover:text-fg sm:inline-flex">
              Features
            </a>
            <a href="#quickstart" className="hidden min-h-9 items-center text-[13px] font-medium text-muted hover:text-fg sm:inline-flex">
              Quick start
            </a>
            <Link
              href="/hub/"
              className="inline-flex min-h-9 items-center justify-center rounded-md border border-accent bg-accent px-3 text-[13px] font-medium text-accent-fg transition-colors duration-150 hover:brightness-110"
            >
              Open dashboard
            </Link>
          </nav>
        </div>
      </header>

      <main>
        <section className="border-b border-line">
          <div className="mx-auto grid max-w-6xl gap-10 px-4 py-16 md:grid-cols-[1.15fr_0.85fr] md:items-center md:px-6 md:py-24">
            <div>
              <p className="font-mono text-[11px] font-semibold uppercase tracking-[0.12em] text-accent">
                Open source · self-hosted
              </p>
              <h1 className="mt-3 max-w-2xl text-4xl font-semibold leading-[1.08] tracking-[-0.03em] text-fg sm:text-5xl">
                One endpoint for Claude, Codex, Gemini and your agents.
              </h1>
              <p className="mt-5 max-w-xl text-base leading-7 text-muted">
                CLIProxyAPI Hub sits in front of your model subscriptions and API keys. It routes requests across
                accounts, keeps usage and quota visible, and gives every machine its own revocable key.
              </p>
              <div className="mt-7 flex flex-wrap items-center gap-3">
                <Link
                  href="/hub/"
                  className="inline-flex min-h-10 items-center justify-center rounded-md border border-accent bg-accent px-4 text-sm font-medium text-accent-fg transition-colors duration-150 hover:brightness-110"
                >
                  Open the dashboard
                </Link>
                <a
                  href="#quickstart"
                  className="inline-flex min-h-10 items-center justify-center rounded-md border border-line-strong bg-surface px-4 text-sm font-medium text-fg transition-colors duration-150 hover:bg-surface-2"
                >
                  Quick start
                </a>
              </div>
              <dl className="mt-10 grid max-w-xl grid-cols-2 gap-px overflow-hidden rounded-lg border border-line bg-line sm:grid-cols-4">
                <div className="bg-surface px-3 py-3">
                  <dt className="text-[11px] text-muted">Clients</dt>
                  <dd className="mt-0.5 text-[13px] font-semibold">Claude · Codex · Gemini</dd>
                </div>
                <div className="bg-surface px-3 py-3">
                  <dt className="text-[11px] text-muted">Routing</dt>
                  <dd className="mt-0.5 text-[13px] font-semibold">Subscriptions + keys</dd>
                </div>
                <div className="bg-surface px-3 py-3">
                  <dt className="text-[11px] text-muted">Access</dt>
                  <dd className="mt-0.5 text-[13px] font-semibold">Per-machine keys</dd>
                </div>
                <div className="bg-surface px-3 py-3">
                  <dt className="text-[11px] text-muted">License</dt>
                  <dd className="mt-0.5 text-[13px] font-semibold">Open source</dd>
                </div>
              </dl>
            </div>

            <div className="rounded-xl border border-line bg-surface p-5 shadow-sm">
              <div className="flex items-center justify-between gap-3">
                <h2 className="text-sm font-semibold">Live snapshot</h2>
                <span className="inline-flex items-center gap-1.5 rounded bg-ok/12 px-1.5 py-0.5 text-[11px] font-semibold text-ok">
                  <span aria-hidden className="size-1.5 rounded-full bg-ok" />
                  Healthy
                </span>
              </div>
              <div className="mt-4 grid grid-cols-2 gap-px overflow-hidden rounded-lg border border-line bg-line">
                <div className="bg-surface px-3 py-3">
                  <div className="text-[11px] text-muted">Requests</div>
                  <div className="tnum mt-0.5 text-xl font-semibold">128.4k</div>
                  <div className="text-[11px] text-muted">no failures</div>
                </div>
                <div className="bg-surface px-3 py-3">
                  <div className="text-[11px] text-muted">Cache hit</div>
                  <div className="tnum mt-0.5 text-xl font-semibold">61%</div>
                  <div className="text-[11px] text-ok">saving tokens</div>
                </div>
                <div className="bg-surface px-3 py-3">
                  <div className="text-[11px] text-muted">Accounts</div>
                  <div className="tnum mt-0.5 text-xl font-semibold">4 / 4</div>
                  <div className="text-[11px] text-muted">all accounts OK</div>
                </div>
                <div className="bg-surface px-3 py-3">
                  <div className="text-[11px] text-muted">Client keys</div>
                  <div className="tnum mt-0.5 text-xl font-semibold">6</div>
                  <div className="text-[11px] text-muted">machines and agents</div>
                </div>
              </div>
              <div className="mt-4 grid gap-2">
                {["Claude · plan healthy", "Codex · plan healthy", "Gemini · API key active"].map((line) => (
                  <div key={line} className="flex items-center justify-between rounded-md border border-line bg-bg px-3 py-2 text-[12px]">
                    <span className="min-w-0 truncate text-fg">{line}</span>
                    <span className="inline-flex items-center gap-1.5 text-ok">
                      <span aria-hidden className="size-1.5 rounded-full bg-ok" />
                      ready
                    </span>
                  </div>
                ))}
              </div>
              <p className="mt-3 text-[11px] text-muted">
                Illustrative snapshot. The dashboard shows the live state of your own hub.
              </p>
            </div>
          </div>
        </section>

        <section id="features" className="scroll-mt-16 border-b border-line">
          <div className="mx-auto max-w-6xl px-4 py-16 md:px-6">
            <div className="max-w-2xl">
              <h2 className="text-2xl font-semibold tracking-[-0.02em]">Built for a mixed fleet of CLI clients</h2>
              <p className="mt-2 text-[15px] leading-6 text-muted">
                One hub keeps credentials, routing and visibility in a single place, whether you run one laptop or a
                rack of build machines and agents.
              </p>
            </div>
            <div className="mt-8 grid gap-3 sm:grid-cols-2">
              {features.map((feature) => (
                <article key={feature.title} className="rounded-xl border border-line bg-surface p-5">
                  <h3 className="text-base font-semibold">{feature.title}</h3>
                  <p className="mt-2 text-sm leading-6 text-muted">{feature.body}</p>
                </article>
              ))}
            </div>
          </div>
        </section>

        <section className="border-b border-line">
          <div className="mx-auto max-w-6xl px-4 py-16 md:px-6">
            <div className="grid gap-8 md:grid-cols-[0.8fr_1.2fr] md:items-start">
              <div>
                <h2 className="text-2xl font-semibold tracking-[-0.02em]">Supported providers</h2>
                <p className="mt-2 text-[15px] leading-6 text-muted">
                  Sign in to subscription plans or add pay-per-token keys. The hub presents them through standard
                  provider endpoints so existing tools keep working.
                </p>
              </div>
              <ul className="grid gap-2 sm:grid-cols-2">
                {providers.map((provider) => (
                  <li key={provider.name} className="rounded-lg border border-line bg-surface px-4 py-3">
                    <div className="font-mono text-[12px] font-semibold uppercase tracking-[0.06em] text-accent">
                      {provider.name}
                    </div>
                    <p className="mt-1 text-[13px] leading-5 text-muted">{provider.detail}</p>
                  </li>
                ))}
              </ul>
            </div>
          </div>
        </section>

        <section id="quickstart" className="scroll-mt-16 border-b border-line bg-surface">
          <div className="mx-auto grid max-w-6xl gap-8 px-4 py-16 md:grid-cols-[0.85fr_1.15fr] md:items-start md:px-6">
            <div>
              <h2 className="text-2xl font-semibold tracking-[-0.02em]">Point a client at the hub</h2>
              <p className="mt-2 text-[15px] leading-6 text-muted">
                Create a per-machine key in the dashboard, then set the provider base URL and key in the client&apos;s
                environment. Claude Code, Codex, OpenCode and any OpenAI-compatible tool connect the same way.
              </p>
              <ol className="mt-5 grid list-decimal gap-2 pl-5 text-sm leading-6 text-muted">
                <li>Sign in to the hub and connect at least one subscription or API key.</li>
                <li>Create an API key for the machine or agent that will call the hub.</li>
                <li>Set the client base URL to your hub and use that key.</li>
              </ol>
            </div>
            <div className="overflow-hidden rounded-xl border border-line bg-bg">
              <div className="flex items-center justify-between border-b border-line px-4 py-2.5">
                <span className="font-mono text-[11px] font-semibold uppercase tracking-[0.08em] text-muted">
                  curl
                </span>
                <span className="font-mono text-[11px] text-muted">messages endpoint</span>
              </div>
              <pre className="tnum overflow-x-auto p-4 text-xs leading-relaxed text-fg">
                <code>{curlSnippet}</code>
              </pre>
            </div>
          </div>
        </section>

        <section>
          <div className="mx-auto flex max-w-6xl flex-col items-start justify-between gap-6 px-4 py-14 md:flex-row md:items-center md:px-6">
            <div>
              <h2 className="text-2xl font-semibold tracking-[-0.02em]">Bring your own keys and plans</h2>
              <p className="mt-2 max-w-xl text-[15px] leading-6 text-muted">
                CLIProxyAPI is open source and runs on your own host. Manage subscriptions, keys and usage from the
                dashboard behind your hub&apos;s login gate.
              </p>
            </div>
            <Link
              href="/hub/"
              className="inline-flex min-h-10 shrink-0 items-center justify-center rounded-md border border-accent bg-accent px-4 text-sm font-medium text-accent-fg transition-colors duration-150 hover:brightness-110"
            >
              Open the dashboard
            </Link>
          </div>
        </section>
      </main>

      <footer className="border-t border-line bg-surface">
        <div className="mx-auto flex max-w-6xl flex-col gap-2 px-4 py-6 text-[12px] text-muted sm:flex-row sm:items-center sm:justify-between md:px-6">
          <p>CLIProxyAPI Hub · one endpoint for your model subscriptions and agents.</p>
          <p className="font-mono">Open source · self-hosted</p>
        </div>
      </footer>
    </div>
  );
}
