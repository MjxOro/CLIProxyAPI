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
ci_note_file="$state_dir/ci-gate-note"
fail_stamp_file="$state_dir/last-failed-at"
# A failed deploy is retried after this cooldown instead of being skipped forever:
# transient failures (network, busy host, flaky build) must not strand a commit.
fail_retry_seconds="${HUB_AUTO_DEPLOY_RETRY_SECONDS:-900}"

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
	branch="${HUB_DEPLOY_BRANCH:-main}"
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

# Every non-forced deploy (host timer and workflow_dispatch) ships only commits whose hub-ci run
# passed; only explicit --force skips the gate. Each gate message is logged once, not on every poll.
ci_note() {
	[[ -f $ci_note_file && "$(<"$ci_note_file")" == "$1" ]] && return
	printf '%s\n' "$1" >"$ci_note_file"
	log "$1"
}
if ((force == 0)); then
	gh_repo="${HUB_GH_REPO:-$(git -C "$repo" remote get-url origin | sed -E 's#^(https://github\.com/|git@github\.com:)##; s#\.git$##')}"
	if ! ci="$(gh run list --repo "$gh_repo" --workflow hub-ci.yml --commit "$remote_sha" --limit 1 --json status,conclusion --jq '.[0] | "\(.status // "") \(.conclusion // "")"') "; then
		log "could not read hub-ci status for $remote_sha; not deploying"
		exit 1
	fi
	ci="$(printf '%s' "$ci" | sed -E 's/^[[:space:]]+|[[:space:]]+$//g')"
	case $ci in
		"completed success") ;;
		completed*)
			ci_note "hub-ci concluded '${ci#completed }' for origin/$branch ($remote_sha); not deploying"
			if ((from_ci == 1)); then
				exit 1
			fi
			exit 0
			;;
		*)
			ci_note "waiting for hub-ci to pass on origin/$branch ($remote_sha)"
			if ((from_ci == 1)); then
				exit 1
			fi
			exit 0
			;;
	esac
fi
if ((force == 0 && from_ci == 0)) && [[ $remote_sha == "$last_fail" ]]; then
	now="$(date +%s)"
	failed_at=""
	[[ -f $fail_stamp_file ]] && failed_at="$(tr -d '[:space:]' <"$fail_stamp_file")"
	if [[ $failed_at =~ ^[0-9]+$ ]] && ((now - failed_at < fail_retry_seconds)); then
		log "origin/$branch ($remote_sha) failed deploy ${failed_at:+$((now - failed_at))s ago}; retrying after ${fail_retry_seconds}s"
		exit 0
	fi
	log "retrying previously failed deploy of origin/$branch ($remote_sha)"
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
	rm -f "$last_fail_file" "$fail_stamp_file"
	log "deployed origin/$branch at $remote_sha"
else
	printf '%s\n' "$remote_sha" >"$last_fail_file"
	date +%s >"$fail_stamp_file"
	log "deploy failed for origin/$branch at $remote_sha; previous container remains active; retrying after ${fail_retry_seconds}s"
	exit 1
fi