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
  paste the `http://localhost:...` address the browser fails to open. For **Google Antigravity
  (Gemini)**, paste the authorization code Google shows instead.
- **Gemini (API key)**: optional, pay per token. Paste a key from Google AI Studio
  (aistudio.google.com/apikey, on a project with billing on).
- **Agents on this box → Antigravity CLI (agy) → Sign in**: signs in the host's own `agy` (the
  one terminals and agents on this box run), not the hub's Gemini models. Needs `agy` in
  `~/.local/bin`, Go and util-linux `script` on the host, and lingering (`loginctl enable-linger`).
- **Create an API key** for each machine, server or agent, and copy the setup it shows.
  Revoke keys you no longer use.

### Google AI plan models through agy

The hub serves the Google AI plan's models (`agy/gemini-4-hydrogen`, `agy/gemini-4-neon`,
`agy/gemini-4-carbon`, `agy/claude-opus-5-5`, ...) through the
[cliproxy-antigravity](https://github.com/adeebahmad01/cliproxy-antigravity) plugin, which runs
the unmodified `agy` CLI headless and hands it the client's tools: agy decides, the client's
harness runs the tool calls. agy keeps its own login in `HUB_DATA_DIR/agy-accounts`; sign it in
from **Subscriptions → Google Antigravity (Gemini)**.

- Plugin: `HUB_DATA_DIR/plugins/cliproxy-antigravity.so` (a release from its GitHub page,
  checked against the release's `checksums.txt`), configured in the hub config as below.
  `mode: "acp"` is required: the plugin's default, `print`, starts a new `agy -p` for every
  request and replays the whole transcript, so agy's prompt cache never hits. In `acp` mode it
  keeps one resident `agy acp` per account and reuses the session whose transcript matches.

  ```yaml
  plugins:
      enabled: true
      dir: "/data/plugins"
      configs:
          cliproxy-antigravity:
              enabled: true
              mode: "acp"
              binary_path: "/opt/agy/agy"
              accounts_dir: "/data/agy-accounts"
              workdir: "/data/agy-workspace"
  ```
- agy: the host's `HUB_AGY_DIR` (normally `~/.local/bin`) is mounted read-only at `/opt/agy`,
  so the daily `agy update` on the host reaches the container.
- One model per family: the plugin also lists every model once per effort
  (`agy/gemini-4-neon-high`) plus two built-in placeholders; `oauth.excluded-models.agy` hides
  those. The base model carries agy's efforts as its reasoning levels, and the client's reasoning
  level becomes `agy --effort`.

### Remote agy terminal agent (`/v1/agy`)

Any harness with a hub API key can also use the host's unmodified `agy` as a persistent
terminal agent over `/v1/agy/*` (forwarded through `agent-login.sock` to `cliproxy-agent-login`):

- `GET /v1/agy` discovers availability, host, models/efforts, quota and open sessions.
- `POST /v1/agy/sessions` and `POST /v1/agy/sessions/:id/turns` run `agy --output-format stream-json`
  natively with `--conversation <id>` so `agy` keeps its own tools and warm prompt cache.
- `PUT /v1/agy/sessions/:id/workspace`, `GET /v1/agy/sessions/:id/diff` and `GET /v1/agy/sessions/:id/files/*`
  let remote devices sync a repo snapshot and pull edits back as a git patch.
- Google OAuth login routes (`/agy/login`, `/agy/code`) remain exclusively behind oauth2-proxy on `/v8/management/agents/*`.

Logs: `docker logs -f cliproxy-hub`, `docker logs -f cliproxy-hub-auth`,
`journalctl --user -u cliproxy-agent-login -f` and `journalctl --user -u 'cliproxy-agent-update@*'`.
