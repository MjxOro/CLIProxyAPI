#!/usr/bin/env bash
# Serialized auto-update & zero-downtime deploy driver for the CLIProxyAPI subscription hub.
# Invoked either by GitHub Actions (.github/workflows/hub-deploy.yml) or the host systemd user
# timer (cliproxy-hub-autodeploy.timer).
#
# Builds from an isolated detached git worktree under ~/.local/state/cliproxy-hub-deploy/worktree
# so local work or feature branches in the main checkout are never touched.
#
# Usage:
#   deploy/hub/auto-deploy.sh [--branch <name>] [--force] [--from-ci]
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
repo="$(cd "$here/../.." && pwd)"
state_dir="${XDG_STATE_HOME:-$HOME/.local/state}/cliproxy-hub-deploy"
worktree="$state_dir/worktree"
lock_file="$state_dir/deploy.lock"
last_ok_file="$state_dir/last-deployed-sha"
last_fail_file="$state_dir/last-failed-sha"

branch=""
force=0
from_ci=0

while (($# > 0)); do
	case $1 in
		--branch)
			branch="${2:?--branch requires a value}"
			shift 2
			;;
		--force)
			force=1
			shift
			;;
		--from-ci)
			from_ci=1
			shift
			;;
		*)
			echo "usage: $0 [--branch <name>] [--force] [--from-ci]" >&2
			exit 2
			;;
	esac
done

if [[ -z $branch && -f "$here/.env" ]]; then
	branch="$(grep -E '^HUB_DEPLOY_BRANCH=' "$here/.env" | tail -n1 | cut -d= -f2- | tr -d "\"'" || true)"
fi
if [[ -z $branch ]]; then
	branch="${HUB_DEPLOY_BRANCH:-feat/subscription-hub}"
fi

mkdir -p "$state_dir"
exec 9>"$lock_file"
flock -w 600 9

log() { printf 'auto-deploy: %s %s\n' "$(date -u +%T)" "$*"; }

remote_sha="$(git -C "$repo" ls-remote origin "refs/heads/$branch" 2>/dev/null | awk '{print $1}' | head -n1 || true)"
if [[ -z $remote_sha ]]; then
	log "branch origin/$branch not found; skipping"
	exit 0
fi

last_ok=""
[[ -f $last_ok_file ]] && last_ok="$(tr -d '[:space:]' <"$last_ok_file")"
last_fail=""
[[ -f $last_fail_file ]] && last_fail="$(tr -d '[:space:]' <"$last_fail_file")"

if ((force == 0)) && [[ $remote_sha == "$last_ok" ]]; then
	exit 0
fi
if ((force == 0 && from_ci == 0)) && [[ $remote_sha == "$last_fail" ]]; then
	log "origin/$branch ($remote_sha) previously failed deploy; waiting for a newer commit (or run with --force)"
	exit 0
fi

log "updating deploy worktree to origin/$branch ($remote_sha)"
git -C "$repo" fetch --quiet origin "$branch"

if [[ ! -e "$worktree/.git" ]]; then
	rm -rf "$worktree"
	git -C "$repo" worktree prune
	git -C "$repo" worktree add --detach "$worktree" "$remote_sha" >/dev/null
else
	git -C "$worktree" checkout --detach --force "$remote_sha" >/dev/null
	git -C "$worktree" clean -fdx >/dev/null
fi

if HUB_SOURCE_DIR="$worktree" "$here/deploy.sh"; then
	printf '%s\n' "$remote_sha" >"$last_ok_file"
	rm -f "$last_fail_file"
	log "deployed origin/$branch at $remote_sha"
else
	printf '%s\n' "$remote_sha" >"$last_fail_file"
	log "deploy failed for origin/$branch at $remote_sha; previous container remains active"
	exit 1
fi