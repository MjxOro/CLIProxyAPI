# Hub deployment (Docker + Traefik + Google sign-in)

Runs the subscription hub as a container on the Traefik edge network, starts it at boot
through systemd, and puts every browser page behind a Google login.

```mermaid
flowchart LR
  client[Claude Code / Codex / agents] -- "API key" --> traefik
  browser[Browser / phone] --> traefik
  traefik[Traefik :443] -- "/v1, /backend-api, /openai, /healthz" --> hub[cliproxy-hub :8317]
  traefik -- "/, /_next/, /icon.svg" --> hub
  traefik -- "everything else + X-Management-Gate" --> auth[oauth2-proxy :4180]
  auth -- "Google login, allowlisted email" --> hub
```

| Path | Who can use it |
| --- | --- |
| `/`, `/_next/*`, `/icon.svg` | Public landing page and its static assets (no gate header) |
| `/v1/*`, `/v1beta/*`, `/backend-api/*`, `/openai/*` | Anything with an API key from the dashboard |
| `/hub/*`, `/hub.html`, `/management.html`, `/v8/management/*`, everything else | A Google account listed in `allowed-emails.txt` |
| `127.0.0.1:8317` on the host | Local clients; API key or management key as usual |

Traefik adds `X-Management-Gate: <MANAGEMENT_GATE_SECRET>` only on the oauth2-proxy
route and strips it on the API route. The proxy skips the management key for requests
carrying it, so after the Google login the dashboard needs nothing else.

## Files

| File | Tracked | Purpose |
| --- | --- | --- |
| `compose.yml`, `proxy.conf` | yes | Always-on nginx front door (`cliproxy-hub`), blue/green backend slots (`cliproxy-blue`/`cliproxy-green`), and `cliproxy-hub-auth` (oauth2-proxy) |
| `deploy.sh` | yes | Zero-downtime blue/green build + swap + conditional helper update; `--install` installs systemd units, `--start` boots the active slot |
| `auto-deploy.sh` | yes | Locked auto-deploy driver (clean detached worktree -> zero-downtime `deploy.sh`), invoked by GitHub Actions or `cliproxy-hub-autodeploy.timer` |
| `cliproxy-hub.service` | yes | systemd unit: `deploy.sh --start` at boot |
| `cliproxy-agent-login.service` | yes | systemd user unit for the host-side agent sign-in & persistent `/v1/agy` session helper (`cmd/agent-login`); `deploy.sh` installs it |
| `cliproxy-agent-update@.service`, `cliproxy-agent-update@.timer` | yes | systemd user units: daily `claude update` and `agy update` on the host (`@claude`, `@agy`); `deploy.sh` installs and enables them |
| `cliproxy-hub-autodeploy.service`, `cliproxy-hub-autodeploy.timer` | yes | Optional fallback systemd user units (`HUB_ENABLE_AUTODEPLOY_TIMER=1`): polls `origin/<HUB_DEPLOY_BRANCH>` every 2m |
| `traefik-route.yml` | yes | Template for the Traefik file route |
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

## Updating & Zero-Downtime CI/CD

Every deploy runs blue/green behind the always-on `cliproxy-hub` nginx front door: the standby slot
(`cliproxy-blue` or `cliproxy-green`) builds and boots beside live traffic, passes `/healthz` with the
new commit SHA, receives traffic atomically via `nginx -s reload` (preserving active SSE streams), and
the old slot drains (`CLIPROXY_SHUTDOWN_DRAIN_MS=3000` -> `/healthz` 503 + graceful HTTP shutdown) before
stopping. If the new container fails health checks, it is removed and the old slot keeps serving.

```bash
deploy/hub/deploy.sh               # manual zero-downtime deploy from current checkout
deploy/hub/auto-deploy.sh --force  # deploy origin/<HUB_DEPLOY_BRANCH> from a clean worktree
```

Continuous integration and deployment run on the host's self-hosted GitHub Actions runner
(`[self-hosted, cliproxy-hub]`, installed as `actions.runner.MjxOro-CLIProxyAPI.kitchen-cliproxy.service`):
- **CI (`.github/workflows/hub-ci.yml`):** triggered on `push` (never `pull_request`, so external
  fork PRs cannot run on the host runner) and manual dispatch. Validates `web/hub`, deploy scripts
  + safety oracles, and Go formatting/vet/tests/builds while satisfying `main`'s required checks.
- **Deploy (`.github/workflows/hub-deploy.yml`):** triggered immediately via `workflow_run` when
  `hub-ci` succeeds on `main` (and via manual `workflow_dispatch`), invoking `auto-deploy.sh`
  (serialized via `flock` in an isolated detached worktree).
- **Optional fallback timer (`cliproxy-hub-autodeploy.timer`):** disabled by default now that
  GitHub Actions deploys `main` directly; opt in with `HUB_ENABLE_AUTODEPLOY_TIMER=1`.

Never `docker restart` or `docker compose up` a backend slot by hand to apply a change: run
`deploy/hub/deploy.sh` (code) or `sudo systemctl reload cliproxy-hub` (`.env`). nginx re-resolves the
slot name every 5 seconds, so a restarted slot recovers on its own, but a restart still drops every
request in flight.

Changing only `.env` or `allowed-emails.txt`: `sudo systemctl reload cliproxy-hub`
(oauth2-proxy also reloads the allowlist on its own).
The host's `claude` and `agy` update themselves once a day through the
`cliproxy-agent-update@claude.timer` and `cliproxy-agent-update@agy.timer` user timers (each
runs that CLI's own `update`; a CLI missing from `~/.local/bin` is skipped). Update now with
`systemctl --user start cliproxy-agent-update@agy.service`; next runs:
`systemctl --user list-timers 'cliproxy-agent-update@*'`.

## Day to day

Open `https://<HUB_HOST>/` for the public landing page (or go straight to the dashboard at `/hub/`), sign in with Google, then
use its sections (Overview with every account's 5-hour and weekly limits side by side, Usage
with hourly and daily charts per account and machine, Subscriptions, Agents, API keys):

- **Add a subscription / Sign in again**: provider sign-in. For browser flows, approve, then
  paste the `http://localhost:...` address the browser fails to open. For **Google Antigravity
  (Gemini)**, paste the authorization code Google shows instead.
- **Gemini (API key)**: optional, pay per token. Paste a key from Google AI Studio
  (aistudio.google.com/apikey, on a project with billing on).
- **Meta (Muse API key)**: optional, pay per token. Paste a Meta Model API key from
  dev.meta.ai/api-keys to expose Meta Muse models (`muse-spark-1.3`, `muse-wonder-1.0`,
  `muse-ember-1.0`, etc.).
- **Agents on this box → Antigravity CLI (agy) → Sign in**: signs in the host's own `agy` (the
  one terminals and agents on this box run), not the hub's Gemini models. Needs `agy` in
  `~/.local/bin`, Go and util-linux `script` on the host, and lingering (`loginctl enable-linger`).
- **Create an API key** for each machine, server or agent, and copy the setup it shows.
  Revoke keys you no longer use.

### Google AI plan models through host `agy` (`/model` → `/v1/agy`)

When `agent-login.sock` is present in `HUB_DATA_DIR`, the hub registers the host's signed-in `agy`
models (`agy/gemini-4-hydrogen`, `agy/gemini-4-neon`, `agy/gemini-4-carbon`, `agy/claude-opus-5-5`,
...) natively under provider `agy-host`. Picking `agy/gemini-4-neon` in OMP or Claude Code's `/model` picker routes into
persistent `/agy/sessions` on `cliproxy-agent-login`:

- Unmodified `agy` runs with its own tools, `--mode auto`, `--dangerously-skip-permissions`, and
  `--conversation <id>` (client `tools` are never forwarded).
- Client session IDs bind to persistent host sessions (`hub-sess:<hash>`), surviving hub deploys and
  sending only the new user delta on follow-up turns so `agy`'s native prompt cache stays warm (~93%+).
- Working directory is detected from the harness's prompt (`X-Agy-Cwd`, OMP, or Claude Code) on the
  hub host, falling back automatically to a managed workspace for remote devices.
- One model per family with effort levels (`low`/`medium`/`high`/`xhigh`/`max`) mapped from the
  harness's reasoning slider (`oauth.excluded-models.agy` and `oauth.excluded-models.agy-host` both apply).
- Sign the host's `agy` in from **Agents on this box → Antigravity CLI (agy) → Sign in**.
### Remote agy terminal agent (`/v1/agy`)

Any harness with a hub API key can also use the host's unmodified `agy` as a persistent
terminal agent over `/v1/agy/*` (forwarded through `agent-login.sock` to `cliproxy-agent-login`):

- `GET /v1/agy` discovers availability, host, models/efforts, quota and open sessions.
- `POST /v1/agy/sessions` and `POST /v1/agy/sessions/:id/turns` run `agy --output-format stream-json`
  natively with `--conversation <id>` so `agy` keeps its own tools and warm prompt cache.
- `"mode": "plan"` sessions are read-only: the hub denies file writes, shell commands, MCP tools and
  browser actions, so a remote device can ask for a plan without `agy` changing the hub host.
- `PUT /v1/agy/sessions/:id/workspace`, `GET /v1/agy/sessions/:id/diff` and `GET /v1/agy/sessions/:id/files/*`
  let remote devices sync a repo snapshot and pull edits back as a git patch.
- `GET /v1/agy/acp` (WebSocket) runs `agy acp` for any Agent Client Protocol client. `agy`'s own tools
  are off: it uses the MCP servers the client offers from its own loopback, tunneled over the same
  connection, so work happens on the client's machine. `cmd/agy-acp` is the client side: build it
  with `go build ./cmd/agy-acp` and use it wherever a client would start `agy acp`. It reads the hub
  key from `CLIPROXY_API_KEY` or `~/.config/cliproxy/api-key`, and the hub URL from `CLIPROXY_BASE_URL`.
- Google OAuth login routes (`/agy/login`, `/agy/code`) remain exclusively behind oauth2-proxy on `/v8/management/agents/*`.

Logs: `docker logs -f cliproxy-hub`, `docker logs -f cliproxy-hub-auth`,
`journalctl --user -u cliproxy-agent-login -f` and `journalctl --user -u 'cliproxy-agent-update@*'`.
