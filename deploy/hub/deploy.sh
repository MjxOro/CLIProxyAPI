#!/usr/bin/env bash
# Build the hub image from this checkout and (re)start the stack.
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

docker compose ps --format '{{.Name}}\t{{.Status}}'
