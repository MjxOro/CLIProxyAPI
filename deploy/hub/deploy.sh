#!/usr/bin/env bash
# Build the hub image from this checkout and (re)start the stack, plus the host-side agent
# sign-in helper (a user service, so the dashboard can sign the host's agy in) and daily
# update timers for the host's claude and agy.
# Usage: deploy/hub/deploy.sh            # build + restart
#        deploy/hub/deploy.sh --install  # also install, enable and start the systemd unit
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
repo="$(cd "$here/../.." && pwd)"
cd "$here"

for required in .env allowed-emails.txt; do
	if [[ ! -f $required ]]; then
		echo "missing $here/$required (copy the .example file and fill it in)" >&2
		exit 1
	fi
done

HUB_VERSION="$(git -C "$repo" describe --always --dirty)"
HUB_COMMIT="$(git -C "$repo" rev-parse --short HEAD)"
HUB_BUILD_DATE="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
export HUB_VERSION HUB_COMMIT HUB_BUILD_DATE

docker compose build cliproxy
docker compose up -d --wait

if [[ ${1:-} == "--install" ]]; then
	sudo install -m644 "$here/cliproxy-hub.service" /etc/systemd/system/cliproxy-hub.service
	sudo systemctl daemon-reload
	sudo systemctl enable cliproxy-hub.service
	sudo systemctl start cliproxy-hub.service
fi

unit_dir="${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user"
mkdir -p "$unit_dir"

# The agent sign-in helper runs on the host, outside the container, because it starts the
# host's agy. It listens on a socket in the hub data dir, which the container mounts.
if command -v go >/dev/null; then
	hub_data_dir="$(grep -E '^HUB_DATA_DIR=' .env | tail -n1 | cut -d= -f2- | tr -d "\"'")"
	hub_data_dir="${hub_data_dir/#\~/$HOME}"
	mkdir -p "$HOME/.local/bin"
	(cd "$repo" && go build -o "$HOME/.local/bin/cliproxy-agent-login" ./cmd/agent-login)
	unit="$(<"$here/cliproxy-agent-login.service")"
	printf '%s\n' "${unit//@HUB_DATA_DIR@/$hub_data_dir}" >"$unit_dir/cliproxy-agent-login.service"
	systemctl --user daemon-reload
	systemctl --user enable cliproxy-agent-login.service >/dev/null
	systemctl --user restart cliproxy-agent-login.service
	printf 'cliproxy-agent-login\t%s\n' "$(systemctl --user is-active cliproxy-agent-login.service)"
else
	echo "go not found: skipped the agent sign-in helper (the dashboard cannot sign agy in)" >&2
fi

# Keep the host's claude and agy current: a daily user timer runs each CLI's own updater
# (cliproxy-agent-update@<cli>). agy is started per request, so no restart is needed.
install -m644 "$here/cliproxy-agent-update@.service" "$here/cliproxy-agent-update@.timer" "$unit_dir/"
systemctl --user daemon-reload
for cli in claude agy; do
	systemctl --user enable --now "cliproxy-agent-update@$cli.timer" >/dev/null 2>&1
	printf 'cliproxy-agent-update@%s.timer\t%s\n' "$cli" "$(systemctl --user is-active "cliproxy-agent-update@$cli.timer")"
done

docker compose ps --format '{{.Name}}\t{{.Status}}'
