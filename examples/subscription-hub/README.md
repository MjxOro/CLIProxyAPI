# Subscription hub

One always-on machine at home holds every subscription login (Claude Pro/Max, ChatGPT/Codex,
Kimi Code, ...), keeps the tokens fresh, and serves a single endpoint. Every other machine
points Claude Code or Codex at that endpoint instead of logging in itself.

This fork adds four things on top of upstream CLIProxyAPI for this setup:

| Feature | What it does |
| --- | --- |
| `routing.strategy: soonest-reset` | Spends the account whose weekly window resets first. Quota left in a window when it resets is lost, so the account that resets tomorrow is burned before the one that resets in four days. An account with a used-up 5h or weekly window drops to the back until it resets. |
| `-claude-setup-token` | Stores a long-lived (about one year) inference token from `claude setup-token`. It has no refresh token, so nothing rotates and nothing has to be re-authorized until it expires. |
| `-claude-import <dir>` | Imports an existing Claude Code login from a config directory (`~/.claude`, or any `CLAUDE_CONFIG_DIR`), including the macOS keychain. |
| `/hub/` dashboard | Phone-friendly dashboard: each account's health (OK, limited, expiring, needs sign-in), 5h and weekly limits side by side with reset times, token and cache usage over time per account and machine, and which machines use the hub. `/hub.html` redirects there. |

Upstream already provides the rest: automatic token refresh while the service runs, failover
to the next account on a 429, and cooldown of a used-up account until the reset its rate-limit
headers report.

## Ground rules

- The hub must be a machine on a residential connection, not a VPS and not behind a VPN.
  Anthropic in particular is aggressive about logins from datacenter IPs.
- Use Claude subscriptions only from Claude Code through the hub. Do not serve other people's
  traffic with your subscriptions.
- Account bans are possible. Keep this personal.

## 1. Build and install

For a public hostname behind Traefik with Google sign-in, Docker and a boot-time systemd
unit, use [`deploy/hub`](../../deploy/hub/README.md) instead of the steps below; the
dashboard there also creates API keys and runs subscription sign-ins.

```bash
go build -o ~/.local/bin/cli-proxy-api ./cmd/server
mkdir -p ~/.cli-proxy-api && chmod 700 ~/.cli-proxy-api
cp examples/subscription-hub/config.yaml ~/.cli-proxy-api/config.yaml
```

Edit `~/.cli-proxy-api/config.yaml`:

- `management.secret-key`: a random value (`openssl rand -hex 24`). It unlocks the dashboard,
  the management panel and browser logins.
- `access.api-keys`: one key per machine, starting with the machine name, for example
  `laptop-$(openssl rand -hex 16)`. The dashboard identifies machines by that prefix. Until the
  template value is replaced, the proxy API refuses requests.

Run it as a user service so it survives logouts and reboots. Token refresh only happens while
the process runs:

```bash
install -Dm644 examples/subscription-hub/cli-proxy-api.service ~/.config/systemd/user/cli-proxy-api.service
systemctl --user daemon-reload
systemctl --user enable --now cli-proxy-api
loginctl enable-linger "$USER"
```

## 2. Add accounts

Run login commands on the hub with the same config, and `umask 077` so credential files are
private. New auth files are picked up without a restart.

```bash
umask 077
hub() { cli-proxy-api --config ~/.cli-proxy-api/config.yaml "$@"; }
```

### Claude (one entry per account)

Pick one option per account.

**A. Setup token (recommended, no re-auth for a year).** On any machine with a browser, log in
as the account in a throwaway config directory so your normal Claude Code login is untouched:

```bash
CLAUDE_CONFIG_DIR="$(mktemp -d)" claude setup-token
```

Copy the printed `sk-ant-oat01-...` token, then on the hub:

```bash
hub -claude-setup-token -claude-label personal   # paste the token when prompted
hub -claude-setup-token -claude-label work
```

The token is its own grant: the account's other Claude Code logins keep working, and the hub
never has to refresh it. Repeat `claude setup-token` before it expires.

**B. OAuth login, from your phone.** The proxy owns the login and refreshes it about every four
hours while it runs, so you only sign in again when Anthropic revokes the login.

1. Open `https://<hub>.<tailnet>.ts.net:8317/management.html` on your phone, sign in with the
   management key, go to **OAuth Login → Claude**, and tap **Open Link**.
2. Approve access as the account you want to add. The browser then tries to open
   `http://localhost:54545/callback?...` and fails; that is expected.
3. Copy that full URL from the address bar, paste it into **Callback URL**, and tap
   **Submit Callback URL**. The account appears on the dashboard.

Codex and Kimi work the same way from that page (Kimi uses a device code instead of a callback).
From a terminal on the hub, `hub -claude-login -no-browser` does the same and also accepts the
pasted callback URL.

**C. Import an existing Claude Code login.**

```bash
hub -claude-import ~/.claude              # default login
hub -claude-import ~/.claude-acct2        # a CLAUDE_CONFIG_DIR
```

On macOS the login is read from the keychain when the directory has no `.credentials.json`
(the keychain must be unlocked, which an SSH session usually is not). Claude refresh tokens are
single-use: after importing, stop using that login in Claude Code on the source machine, or
whichever side refreshes second is signed out. Prefer option A when the source machine keeps
using the account.

### Kimi Code (Moonshot)

Device-code login, works headless:

```bash
hub -kimi-login       # kimi.com accounts
hub -kimi-ai-login    # kimi.ai accounts
```

### ChatGPT / Codex

```bash
hub -codex-device-login
```

### Check

`ls ~/.cli-proxy-api/*.json` lists one file per account. Set `"disabled": true` in a file to
bench that account; it leaves rotation without a restart.

## 3. Point clients at the hub

Expose the hub privately, for example with Tailscale:

```bash
tailscale serve --bg --https=8317 http://127.0.0.1:8317
```

Claude Code, in `~/.claude/settings.json` on each machine (or a separate `CLAUDE_CONFIG_DIR`
to keep the normal login untouched):

```json
{
  "env": {
    "ANTHROPIC_BASE_URL": "https://<hub>.<tailnet>.ts.net:8317",
    "ANTHROPIC_AUTH_TOKEN": "<your access key>"
  }
}
```

Codex, in `~/.codex/config.toml`:

```toml
model_provider = "cliproxy"

[model_providers.cliproxy]
name = "CLIProxyAPI"
base_url = "https://<hub>.<tailnet>.ts.net:8317/v1"
wire_api = "responses"
requires_openai_auth = false
supports_websockets = true
experimental_bearer_token = "<your access key>"
```

Verify from a client:

```bash
curl -s https://<hub>.<tailnet>.ts.net:8317/v1/models -H "Authorization: Bearer <your access key>" | head -c 300
```

## How routing behaves

With two Claude accounts A (weekly reset in 2 days) and B (weekly reset in 6 days):

1. After a restart nothing is known, so each account gets one request; its response headers
   (`anthropic-ratelimit-unified-5h/7d-*`) reveal its windows.
2. New sessions go to A, because its week ends first. Session affinity keeps a conversation on
   the account it started on, so prompt caches stay warm.
3. When A's 5h or weekly window runs out, the failing request is retried on B in the same
   call, A cools down until the reset reported by Anthropic, and new sessions go to B.
4. When A's window resets it becomes eligible again and, if its week still ends first, is
   preferred again.

Codex accounts rank the same way from their `x-codex-primary/secondary-*` headers. Providers
without quota headers (Kimi, ...) rotate round-robin within their own pool.

## 4. Monitor from your phone

Open `https://<hub>.<tailnet>.ts.net:8317/hub/` and enter the management key (tick
**Remember on this device** to stay signed in; the key is stored in browser storage, not
encrypted). The page refreshes every 30 seconds and shows:

- **Accounts** grouped by provider, each with a health badge:
  - **Sign in**: the login was rejected or its token expired with no way to refresh. Tap
    **Sign in again** to open the OAuth page and follow step 2B.
  - **Expiring**: a fixed token (setup token, or a token without refresh) expires within 7 days.
  - **Limited**: a 5h or weekly window is used up, or the account is cooling down after a 429.
  - **OK** and **Disabled**.
- **5h and weekly bars** for Claude and Codex accounts with the reset countdown, read from the
  rate-limit headers of the account's last response (they appear after its first request).
- **Token usage** per account and per machine since the hub started: requests, input/output,
  cache read/write and cache hit rate. A low cache hit rate with high cache writes means sessions
  are hopping accounts; check that `session-affinity` is on.
- **Machines**: each client key with its last request time, address and client version.
  **Rejected clients** lists addresses that sent a wrong or missing key.

Counters are kept in memory and reset when the hub restarts. The data comes from
`GET /v8/management/observability/hub` if you want to script alerts.

## When something breaks

- **Sign in** on the dashboard / `invalid_grant`: the refresh chain is dead (often because
  another client refreshed the same login). Sign in again (step 2B), or switch that account to
  a setup token.
- One account per provider has nowhere to fail over. Add a second account if you can.
- The dashboard says "remote management disabled": set `management.allow-remote: true`.
