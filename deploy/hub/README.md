# Hub deployment (Docker + Traefik + Google sign-in)

Runs the subscription hub as a container on the Traefik edge network, starts it at boot
through systemd, and puts every browser page behind a Google login.

```mermaid
flowchart LR
  client[Claude Code / Codex / agents] -- "API key" --> traefik
  browser[Browser / phone] --> traefik
  traefik[Traefik :443] -- "/v1, /backend-api, /openai, /healthz" --> hub[cliproxy-hub :8317]
  traefik -- "everything else + X-Management-Gate" --> auth[oauth2-proxy :4180]
  auth -- "Google login, allowlisted email" --> hub
```

| Path | Who can use it |
| --- | --- |
| `/v1/*`, `/v1beta/*`, `/backend-api/*`, `/openai/*` | Anything with an API key from the dashboard |
| `/hub/`, `/management.html`, `/v8/management/*`, everything else | A Google account listed in `allowed-emails.txt` |
| `127.0.0.1:8317` on the host | Local clients; API key or management key as usual |

Traefik adds `X-Management-Gate: <MANAGEMENT_GATE_SECRET>` only on the oauth2-proxy
route and strips it on the API route. The proxy skips the management key for requests
carrying it, so after the Google login the dashboard needs nothing else.

## Files

| File | Tracked | Purpose |
| --- | --- | --- |
| `compose.yml` | yes | `cliproxy-hub` (image `cliproxy-hub:current`) and `cliproxy-hub-auth` (oauth2-proxy) |
| `deploy.sh` | yes | Build from this checkout and restart; `--install` also installs the systemd unit |
| `cliproxy-hub.service` | yes | systemd unit: `docker compose up -d --wait --no-build` at boot |
| `cliproxy-agent-login.service` | yes | systemd user unit for the host-side agent sign-in helper (`cmd/agent-login`); `deploy.sh` installs it |
| `cliproxy-agent-update@.service`, `cliproxy-agent-update@.timer` | yes | systemd user units: daily `claude update` and `agy update` on the host (`@claude`, `@agy`); `deploy.sh` installs and enables them |
| `traefik-route.yml` | yes | Template for the Traefik file route |
| `.env` | no | Hostname, data dir, Google client, cookie and gate secrets (`.env.example`) |
| `allowed-emails.txt` | no | Google accounts allowed in, one per line (`allowed-emails.example.txt`) |

Hub data (config and subscription logins) lives in `HUB_DATA_DIR`, mounted at `/data`
and owned by the host user. The container config must keep at least one API key, set
`management.allow-remote: true`, a `management.secret-key`, and `server.trusted-proxies`
covering the edge network so client addresses are real.

## First install

1. Google Cloud Console: APIs & Services, Credentials, Create OAuth client ID, Web
   application. Authorized redirect URI: `https://<HUB_HOST>/oauth2/callback`.
2. `cp .env.example .env` and fill it in; `cp allowed-emails.example.txt allowed-emails.txt`
   and list your Google address (keep the file world-readable: oauth2-proxy runs as a
   different user).
3. DNS: an A record for `HUB_HOST` pointing at the edge, DNS-only (grey cloud) so long
   streaming requests are not cut by Cloudflare's proxy timeout.
4. Route: render `traefik-route.yml` with the hostname and `MANAGEMENT_GATE_SECRET` into the
   edge's routes directory (homehost: `infra/traefik/routes/cliproxy.yml`, mode 600, kept out
   of git). Traefik picks it up without a restart and issues the certificate.
5. `./deploy.sh --install`

## Updating

```bash
git pull && deploy/hub/deploy.sh
```

Changing only `.env` or `allowed-emails.txt`: `sudo systemctl reload cliproxy-hub`
(oauth2-proxy also reloads the allowlist on its own).

The host's `claude` and `agy` update themselves once a day through the
`cliproxy-agent-update@claude.timer` and `cliproxy-agent-update@agy.timer` user timers (each
runs that CLI's own `update`; a CLI missing from `~/.local/bin` is skipped). Update now with
`systemctl --user start cliproxy-agent-update@agy.service`; next runs:
`systemctl --user list-timers 'cliproxy-agent-update@*'`.

## Day to day

Open `https://<HUB_HOST>/` (it redirects to the dashboard at `/hub/`), sign in with Google, then
use its sections (Overview with every account's 5-hour and weekly limits side by side, Usage
with hourly and daily charts per account and machine, Subscriptions, Agents, API keys):

- **Add a subscription / Sign in again**: provider sign-in. For browser flows, approve, then
  paste the `http://localhost:...` address the browser fails to open.
- **Gemini (API key)**: optional, pay per token. Paste a key from Google AI Studio
  (aistudio.google.com/apikey, on a project with billing on).
- **Agents on this box → Antigravity CLI (agy) → Sign in**: signs the host's own `agy` in
  with your Google account. The host helper starts `agy`'s sign-in, the page shows Google's
  link, and the code Google shows after you approve is typed back into `agy`, which keeps the
  login itself; the hub never sees the tokens. Needs `agy` in `~/.local/bin`, Go and
  util-linux `script` on the host, and lingering (`loginctl enable-linger`).
- **Create an API key** for each machine, server or agent, and copy the setup it shows.
  Revoke keys you no longer use.

### Gemini through agy

Once `agy` is signed in, the hub serves its Gemini models to every client key, in any API
format (Anthropic Messages, OpenAI chat, ...): one entry per model (`gemini-4-hydrogen`,
`gemini-4-neon`, `gemini-4-carbon`). The client's reasoning level (OpenAI `reasoning_effort`,
Anthropic thinking or effort, OMP's thinking level) becomes `agy --effort`, clamped to the
efforts agy offers for that model. Each request is one turn of the real `agy` binary on this
box, run by the host helper with every `agy` tool denied (no commands, files, web or MCP), so
`agy` only answers; agy keeps its own login and no token leaves it. Follow-ups that resend the
history continue the same `agy` conversation. agy's Claude models are not served: their names
would collide with the hub's own Claude models.

**Subscriptions → Google (Antigravity)** signs agy in and writes the provider into the hub
config; **Refresh models** syncs it again after a plan change. The written block:

```yaml
api-keys:
  openai-compatibility:
    - name: agy
      base-url: http://127.0.0.1:8317/agent-bridge/v1   # loopback-only route to the helper
      request-retry: 0
      keys:
        - api-key: "local-agy-bridge"                    # not checked; the route is loopback-only
          proxy-url: "direct"
      models:
        - name: gemini-4-hydrogen
          alias: gemini-4-hydrogen
          display-name: Gemini 4 Hydrogen
          thinking:
            levels: [low, medium, high, xhigh]
```

Logs: `docker logs -f cliproxy-hub`, `docker logs -f cliproxy-hub-auth`,
`journalctl --user -u cliproxy-agent-login -f` and `journalctl --user -u 'cliproxy-agent-update@*'`.
