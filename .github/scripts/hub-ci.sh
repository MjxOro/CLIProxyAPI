#!/usr/bin/env bash
# The subscription hub's checks, shared by .github/workflows/hub-ci.yml (one job per group) and
# .githooks/pre-push (all groups), so a push is held to exactly what CI and branch protection require.
#
# Usage: .github/scripts/hub-ci.sh go|deploy-scripts|web|all
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/../.."

# Ensure Go, Bun, and Node >=20 are on PATH in hook / non-interactive shells.
export PATH="$HOME/.local/bin:$HOME/.bun/bin:/usr/local/go/bin:$PATH"
ensure_node20() {
	local major=0
	if command -v node >/dev/null 2>&1; then
		major="$(node -p 'process.versions.node.split(".")[0]' 2>/dev/null || echo 0)"
	fi
	if ((major < 20)) && [[ -d "$HOME/.nvm/versions/node" ]]; then
		local best=""
		local d
		for d in "$HOME/.nvm/versions/node"/v2[0-9]*/bin "$HOME/.nvm/versions/node"/v[3-9][0-9]*/bin; do
			if [[ -x "$d/node" ]]; then
				best="$d"
			fi
		done
		if [[ -n $best ]]; then
			export PATH="$best:$PATH"
		fi
	fi
}

check_web() {
	ensure_node20
	echo "hub-ci: web/hub"
	(
		cd web/hub
		bun install --frozen-lockfile
		bun run build
		bun run typecheck
		bun test
	)
}

check_deploy_scripts() {
	echo "hub-ci: deploy scripts"
	bash -n deploy/hub/deploy.sh
	bash -n deploy/hub/auto-deploy.sh
	bash -n deploy/hub/verify-web-build.sh
	bash -n deploy/hub/verify-nexus-release.sh
	bash -n .github/scripts/hub-ci.sh
	bash -n .githooks/pre-push
	bash deploy/hub/verify-web-build.sh
	bash deploy/hub/verify-nexus-release.sh
	go test -race -count=1 -v ./deploy/hub/...
}

check_go() {
	echo "hub-ci: go format"
	local unformatted
	unformatted=$(gofmt -l cmd/agent-login cmd/agy-acp deploy/hub internal/acptunnel internal/agentlogin internal/hubstats internal/runtime/executor/agy_session_executor*.go sdk/cliproxy/service_agy_host*.go internal/api/server_agy*.go internal/api/handlers/management/hub*.go sdk/cliproxy/service_fireworks*.go sdk/cliproxy/service_opengateway*.go sdk/cliproxy/auth/fireworks_alias_test.go sdk/cliproxy/usage/manager.go sdk/cliproxy/usage/manager_test.go sdk/cliproxy/auth/conductor_home.go)
	if [[ -n $unformatted ]]; then
		echo "Unformatted files:"
		echo "$unformatted"
		return 1
	fi

	echo "hub-ci: go vet"
	go vet ./cmd/agent-login/... ./cmd/agy-acp/... ./deploy/hub/... ./internal/acptunnel/... ./internal/agentlogin/... ./internal/hubstats/... ./internal/api/... ./internal/config/... ./internal/redisqueue/... ./internal/runtime/executor/... ./sdk/cliproxy/...

	echo "hub-ci: go test"
	go test -race -count=1 ./cmd/agent-login/... ./deploy/hub/... ./internal/agentlogin/... ./internal/hubstats/... ./internal/redisqueue/... ./sdk/cliproxy/usage/...
	go test -count=1 ./internal/config/...
	go test -count=1 ./internal/api/...
	go test -count=1 ./internal/runtime/executor/...
	go test -count=1 ./sdk/cliproxy/...

	echo "hub-ci: go build"
	local out
	out="$(mktemp -d)"
	go build -o "$out/server" ./cmd/server
	go build -o "$out/agent-login" ./cmd/agent-login
	go build -o "$out/agy-acp" ./cmd/agy-acp
	rm -rf "$out"
}

case ${1:-} in
	go) check_go ;;
	deploy-scripts) check_deploy_scripts ;;
	web) check_web ;;
	all)
		# Build web/hub first so embedded dashboard tests in internal/api pass in clean worktrees.
		check_web
		check_deploy_scripts
		check_go
		;;
	*)
		echo "usage: $0 go|deploy-scripts|web|all" >&2
		exit 2
		;;
esac
