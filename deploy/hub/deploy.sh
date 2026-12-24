#!/usr/bin/env bash
# Zero-downtime blue/green deploy for the subscription hub stack, plus the host-side
# cliproxy-agent-login helper and daily CLI / auto-deploy timers.
#
# Usage:
#   deploy/hub/deploy.sh            # zero-downtime build + blue/green swap + helper update
#   deploy/hub/deploy.sh --install  # also install/enable systemd boot & auto-deploy units
#   deploy/hub/deploy.sh --start    # boot/reload active slot + proxy + auth without building
#
# Env:
#   HUB_SOURCE_DIR              checkout/worktree to build from (default: repo root of this script)
#   HUB_HEALTH_TIMEOUT          seconds to wait for new slot healthz (default: 90)
#   HUB_ENABLE_AUTODEPLOY_TIMER set to 1 to enable the optional 2m fallback polling timer
#   HUB_DISABLE_AUTODEPLOY      set to 1 to force skipping cliproxy-hub-autodeploy.timer
set -euo pipefail

if [[ -z ${XDG_RUNTIME_DIR:-} && -d "/run/user/$(id -u)" ]]; then
	export XDG_RUNTIME_DIR="/run/user/$(id -u)"
fi
if [[ -z ${DBUS_SESSION_BUS_ADDRESS:-} && -n ${XDG_RUNTIME_DIR:-} && -S "$XDG_RUNTIME_DIR/bus" ]]; then
	export DBUS_SESSION_BUS_ADDRESS="unix:path=$XDG_RUNTIME_DIR/bus"
fi

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
repo="$(cd "$here/../.." && pwd)"
src="${HUB_SOURCE_DIR:-$repo}"
runtime_dir="$here/.runtime"
health_timeout="${HUB_HEALTH_TIMEOUT:-90}"
cd "$here"

log() { printf 'deploy: %s %s\n' "$(date -u +%T)" "$*"; }

for required in .env allowed-emails.txt; do
	if [[ ! -f $required ]]; then
		echo "missing $here/$required (copy the .example file and fill it in)" >&2
		exit 1
	fi
done

mkdir -p "$runtime_dir"

# `resolve` makes nginx re-query Docker's DNS (127.0.0.11), so a slot container that restarts or is
# recreated with a new IP keeps receiving traffic instead of nginx dialing its old address forever.
write_upstream() {
	local slot=$1
	local tmp="$runtime_dir/upstream.conf.tmp"
	cat >"$tmp" <<EOF
upstream cliproxy_backend {
    zone cliproxy_backend 64k;
    resolver 127.0.0.11 valid=5s ipv6=off;
    server cliproxy-${slot}:8317 resolve;
    keepalive 32;
}
EOF
	mv -f "$tmp" "$runtime_dir/upstream.conf"
}

detect_active_slot() {
	if [[ -f "$runtime_dir/active-slot" ]]; then
		local saved
		saved="$(tr -d '[:space:]' <"$runtime_dir/active-slot")"
		if [[ $saved == "blue" || $saved == "green" ]]; then
			echo "$saved"
			return
		fi
	fi
	if grep -qx 'cliproxy-hub-green' <<<"$(docker ps --format '{{.Names}}')"; then
		echo "green"
	else
		echo "blue"
	fi
}

is_proxy_nginx() {
	local img
	img="$(docker inspect -f '{{.Config.Image}}' cliproxy-hub 2>/dev/null || true)"
	[[ $img == nginx:* ]]
}

wait_slot_ready() {
	local container=$1 want_commit=$2
	local deadline=$((SECONDS + health_timeout))
	while ((SECONDS < deadline)); do
		local state
		state="$(docker inspect -f '{{.State.Status}} {{if .State.Health}}{{.State.Health.Status}}{{end}}' "$container" 2>/dev/null || true)"
		case $state in
			"running healthy")
				local health_ok=1
				if [[ -n $want_commit ]]; then
					local body
					body="$(docker exec "$container" bash -c "exec 3<>/dev/tcp/127.0.0.1/8317 && printf 'GET /healthz HTTP/1.0\r\n\r\n' >&3 && cat <&3" 2>/dev/null || true)"
					if ! grep -q "\"commit\":\"$want_commit\"" <<<"$body"; then
						health_ok=0
					fi
				fi
				if ((health_ok == 1)); then
					local hub_head
					hub_head="$(docker exec "$container" bash -c "exec 3<>/dev/tcp/127.0.0.1/8317 && printf 'GET /hub/ HTTP/1.0\r\nHost: localhost\r\n\r\n' >&3 && head -n 1 <&3" 2>/dev/null || true)"
					if grep -q ' 200 ' <<<"$hub_head"; then
						return 0
					fi
				fi
				;;
			"running unhealthy" | exited* | dead*)
				log "$container entered bad state: $state"
				return 1
				;;
		esac
		sleep 1
	done
	log "$container did not become healthy and serve /hub/ with commit ${want_commit:-any} within ${health_timeout}s"
	return 1
}

wait_edge_commit() {
	local want_commit=$1
	local deadline=$((SECONDS + 20))
	while ((SECONDS < deadline)); do
		local body hub_code
		body="$(curl -fsS --max-time 2 http://127.0.0.1:8317/healthz 2>/dev/null || true)"
		if grep -q "\"commit\":\"$want_commit\"" <<<"$body"; then
			hub_code="$(curl -sS -o /dev/null -w '%{http_code}' --max-time 2 http://127.0.0.1:8317/hub/ 2>/dev/null || true)"
			if [[ $hub_code == "200" ]]; then
				return 0
			fi
		fi
		sleep 0.5
	done
	log "edge http://127.0.0.1:8317 never answered healthy + /hub/ 200 with commit $want_commit"
	return 1
}

# Boot / reload mode (used by cliproxy-hub.service): no build, start last active slot + proxy + auth.
if [[ ${1:-} == "--start" ]]; then
	slot="$(detect_active_slot)"
	write_upstream "$slot"
	printf '%s\n' "$slot" >"$runtime_dir/active-slot"
	export HUB_IMAGE_TAG="current"
	docker compose --profile "$slot" up -d --wait --no-build "cliproxy-$slot"
	docker compose up -d --wait --no-build proxy auth
	docker compose ps --format '{{.Name}}\t{{.Status}}'
	exit 0
fi

HUB_VERSION="$(git -C "$src" describe --always --dirty)"
HUB_COMMIT="$(git -C "$src" rev-parse --short HEAD)"
HUB_BUILD_DATE="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
HUB_IMAGE_TAG="$HUB_COMMIT"
HUB_SOURCE_DIR="$src"
export HUB_VERSION HUB_COMMIT HUB_BUILD_DATE HUB_IMAGE_TAG HUB_SOURCE_DIR

# Every deploy rebuilds the hub dashboard. Build the Dockerfile's web stage first so a
# TypeScript/Next.js failure aborts immediately, before the Go build or any container
# swap; the main image build then reuses these cached layers.
log "building web/hub dashboard from $src/web/hub (fail-fast)"
docker build --target web -f "$src/Dockerfile" "$src"

old_slot="$(detect_active_slot)"
if [[ $old_slot == "blue" ]]; then
	next_slot="green"
else
	next_slot="blue"
fi
old_container="cliproxy-hub-$old_slot"
next_container="cliproxy-hub-$next_slot"

legacy_single=0
if grep -qx 'cliproxy-hub' <<<"$(docker ps -a --format '{{.Names}}')" && ! is_proxy_nginx; then
	legacy_single=1
	next_slot="blue"
	next_container="cliproxy-hub-blue"
fi

log "building cliproxy-hub:$HUB_COMMIT from $src (version=$HUB_VERSION)"
docker compose --profile "$next_slot" build "cliproxy-$next_slot"

log "starting standby slot $next_container beside active traffic"
docker compose --profile "$next_slot" up -d --no-deps --no-build --force-recreate "cliproxy-$next_slot"

if ! wait_slot_ready "$next_container" "$HUB_COMMIT"; then
	log "aborting deploy: keeping existing service up; last logs from $next_container:"
	docker logs --tail 40 "$next_container" >&2 || true
	docker rm -f "$next_container" >/dev/null 2>&1 || true
	exit 1
fi

rollback_cutover() {
	local reason=$1
	log "$reason; reverting upstream to $old_slot and keeping $old_container active"
	if ((legacy_single == 0)); then
		write_upstream "$old_slot"
		if grep -qx 'cliproxy-hub' <<<"$(docker ps --format '{{.Names}}')"; then
			docker exec cliproxy-hub nginx -s reload >/dev/null 2>&1 || true
		fi
	fi
	docker rm -f "$next_container" >/dev/null 2>&1 || true
	exit 1
}

write_upstream "$next_slot"

if ((legacy_single == 1)); then
	log "migrating legacy single cliproxy-hub container to blue/green nginx edge"
	docker rm -f cliproxy-hub >/dev/null 2>&1 || true
	docker compose up -d --wait --no-build proxy || rollback_cutover "proxy start failed"
elif ! grep -qx 'cliproxy-hub' <<<"$(docker ps --format '{{.Names}}')"; then
	docker compose up -d --wait --no-build proxy || rollback_cutover "proxy start failed"
else
	if ! docker exec cliproxy-hub nginx -t >/dev/null; then
		rollback_cutover "nginx config validation failed"
	fi
	if ! docker exec cliproxy-hub nginx -s reload; then
		rollback_cutover "nginx reload failed"
	fi
fi

if ! wait_edge_commit "$HUB_COMMIT"; then
	rollback_cutover "edge verification failed"
fi

# Only promote :current after the standby slot is verified live at the edge, so a failed deploy
# never poisons cliproxy-hub:current used by systemd boot/reload.
if docker image inspect "cliproxy-hub:current" >/dev/null 2>&1; then
	docker tag "cliproxy-hub:current" "cliproxy-hub:previous" >/dev/null 2>&1 || true
fi
docker tag "cliproxy-hub:$HUB_COMMIT" "cliproxy-hub:current"

printf '%s\n' "$next_slot" >"$runtime_dir/active-slot"
log "traffic switched to $next_container (commit $HUB_COMMIT)"

# Keep auth running without disturbing active sessions unless its config changed.
docker compose up -d --no-build --no-recreate auth

# Gracefully drain and remove the previous slot so in-flight requests finish cleanly.
if ((legacy_single == 0)) && grep -qx "$old_container" <<<"$(docker ps -a --format '{{.Names}}')"; then
	log "draining and stopping previous slot $old_container"
	docker stop -t 60 "$old_container" >/dev/null 2>&1 || true
	docker rm "$old_container" >/dev/null 2>&1 || true
fi

if [[ ${1:-} == "--install" ]]; then
	sudo install -m644 "$here/cliproxy-hub.service" /etc/systemd/system/cliproxy-hub.service
	sudo systemctl daemon-reload
	sudo systemctl enable cliproxy-hub.service
	sudo systemctl start cliproxy-hub.service
fi

unit_dir="${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user"
mkdir -p "$unit_dir"

# Host-side agent helper: only restart if the built binary or unit file actually changed,
# and wait briefly if an agy session turn is mid-flight.
if command -v go >/dev/null; then
	hub_data_dir="$(grep -E '^HUB_DATA_DIR=' .env | tail -n1 | cut -d= -f2- | tr -d "\"'")"
	hub_data_dir="${hub_data_dir/#\~/$HOME}"
	mkdir -p "$HOME/.local/bin"
	tmp_bin="$HOME/.local/bin/cliproxy-agent-login.new.$$"
	(cd "$src" && go build -o "$tmp_bin" ./cmd/agent-login)

	helper_changed=0
	if [[ ! -f "$HOME/.local/bin/cliproxy-agent-login" ]]; then
		helper_changed=1
	elif ! cmp -s "$tmp_bin" "$HOME/.local/bin/cliproxy-agent-login"; then
		helper_changed=1
	fi

	rendered_unit="$(<"$here/cliproxy-agent-login.service")"
	rendered_unit="${rendered_unit//@HUB_DATA_DIR@/$hub_data_dir}"
	unit_path="$unit_dir/cliproxy-agent-login.service"
	if [[ ! -f $unit_path ]] || [[ "$(<"$unit_path")" != "$rendered_unit" ]]; then
		printf '%s\n' "$rendered_unit" >"$unit_path"
		helper_changed=1
	fi

	if ((helper_changed == 1)) || ! systemctl --user is-active --quiet cliproxy-agent-login.service; then
		sock="$hub_data_dir/agent-login.sock"
		if [[ -S $sock ]] && command -v curl >/dev/null; then
			wait_deadline=$((SECONDS + 30))
			while ((SECONDS < wait_deadline)); do
				if ! grep -q '"status":"running"' <<<"$(curl -fsS --max-time 2 --unix-socket "$sock" http://agent-login/agy/sessions 2>/dev/null)"; then
					break
				fi
				log "waiting for active agy session turn to finish before restarting helper"
				sleep 2
			done
		fi
		mv -f "$tmp_bin" "$HOME/.local/bin/cliproxy-agent-login"
		systemctl --user daemon-reload
		systemctl --user enable cliproxy-agent-login.service >/dev/null
		systemctl --user restart cliproxy-agent-login.service
	else
		rm -f "$tmp_bin"
		log "cliproxy-agent-login unchanged; skipping helper restart"
	fi
	printf 'cliproxy-agent-login\t%s\n' "$(systemctl --user is-active cliproxy-agent-login.service)"
else
	echo "go not found: skipped the agent sign-in helper (the dashboard cannot sign agy in)" >&2
fi

# Daily CLI update timers for host claude and agy.
install -m644 "$here/cliproxy-agent-update@.service" "$here/cliproxy-agent-update@.timer" "$unit_dir/"
systemctl --user daemon-reload
for cli in claude agy; do
	systemctl --user enable --now "cliproxy-agent-update@$cli.timer" >/dev/null 2>&1
	printf 'cliproxy-agent-update@%s.timer\t%s\n' "$cli" "$(systemctl --user is-active "cliproxy-agent-update@$cli.timer")"
done

# Optional fallback polling timer: hub-deploy.yml deploys main directly on the self-hosted
# runner once hub-ci passes, so keep the 2m timer opt-in via HUB_ENABLE_AUTODEPLOY_TIMER=1.
if [[ -f "$here/cliproxy-hub-autodeploy.service" && -f "$here/cliproxy-hub-autodeploy.timer" ]]; then
	ad_unit="$(<"$here/cliproxy-hub-autodeploy.service")"
	printf '%s\n' "${ad_unit//@REPO_DIR@/$repo}" >"$unit_dir/cliproxy-hub-autodeploy.service"
	install -m644 "$here/cliproxy-hub-autodeploy.timer" "$unit_dir/cliproxy-hub-autodeploy.timer"
	systemctl --user daemon-reload
	if [[ ${HUB_ENABLE_AUTODEPLOY_TIMER:-0} == "1" && ${HUB_DISABLE_AUTODEPLOY:-0} != "1" ]]; then
		systemctl --user enable --now cliproxy-hub-autodeploy.timer >/dev/null 2>&1 || true
		printf 'cliproxy-hub-autodeploy.timer\t%s\n' "$(systemctl --user is-active cliproxy-hub-autodeploy.timer 2>/dev/null || echo inactive)"
	fi
fi

docker compose --profile blue --profile green ps --format '{{.Name}}\t{{.Status}}'