#!/usr/bin/env bash
# Read-only pre-commit / pre-deploy oracle for the Fireworks Nexus + hub plan-savings release.
# Exits non-zero if TLC trace artifacts are present, Go delta files fail gofmt,
# referenced production files or oracle tests/specs are left untracked, dist is unignored,
# or deploy scripts fail syntax checks.
#
# Usage: deploy/hub/verify-nexus-release.sh
set -euo pipefail

export PATH="$HOME/.local/bin:$PATH"
repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$repo"

fail=0
report_fail() {
	echo "FAIL: $*" >&2
	fail=1
}

# 1. No binary TLC trace artifacts under specs/
mapfile -t ttraces < <(find specs -maxdepth 2 -type f \( -name '*TTrace*.bin' -o -name '*.bin' \) | sort)
if ((${#ttraces[@]} > 0)); then
	report_fail "binary TLC trace artifact(s) must be deleted before commit: ${ttraces[*]}"
fi

# 2. gofmt clean across all modified and untracked hub/fireworks/plan Go files
gofmt_targets=(
	internal/hubstats
	internal/api/server_management_v8.go
	internal/api/server_hub_plan_metadata_oracle_test.go
	internal/api/server_hub_plan_savings_oracle_test.go
	internal/api/handlers/management/hub_fireworks_keys.go
	internal/api/handlers/management/hub_fireworks_status.go
	internal/api/handlers/management/hub_fireworks_usage.go
	internal/api/handlers/management/hub_fireworks_usage_oracle_test.go
	internal/api/handlers/management/hub_fireworks_keys_test.go
	internal/api/handlers/management/hub_fireworks_keys_default_oracle_test.go
	internal/api/handlers/management/hub_fireworks_keys_nexus_contract_oracle_test.go
	internal/api/handlers/management/hub_fireworks_keys_nexus_oracle_test.go
	internal/api/handlers/management/hub_fireworks_keys_region_oracle_test.go
	internal/api/handlers/management/hub_plan_price.go
	internal/api/handlers/management/hub_status.go
	internal/api/handlers/management/hub_stencil_keys.go
	internal/config/config_v8_test.go
	internal/config/fireworks_nexus_docs_oracle_test.go
	internal/config/fireworks_nexus_example_oracle_test.go
	internal/runtime/executor/fireworks_nexus_oracle_test.go
	sdk/cliproxy/service_fireworks.go
	sdk/cliproxy/service_fireworks_test.go
	sdk/cliproxy/fireworks_nexus_oracle_test.go
	sdk/cliproxy/fireworks_nexus_runtime_oracle_test.go
	sdk/cliproxy/fireworks_nexus_security_oracle_test.go
	sdk/cliproxy/nexus_contract_oracle_test.go
)
unformatted="$(gofmt -l "${gofmt_targets[@]}")"
if [[ -n $unformatted ]]; then
	report_fail "unformatted Go file(s) (run gofmt -w):"$'\n'"$unformatted"
fi

# 3. Any symbol referenced by tracked server_management_v8.go must have its file tracked
if grep -q 'SetHubPlanPrice' internal/api/server_management_v8.go; then
	if ! git ls-files --error-unmatch internal/api/handlers/management/hub_plan_price.go >/dev/null 2>&1; then
		report_fail "internal/api/handlers/management/hub_plan_price.go is untracked but referenced by internal/api/server_management_v8.go"
	fi
fi

# 4. Rebuilt web/hub static export stays gitignored (Docker rebuilds it in --target web)
if ! git check-ignore -q internal/api/hubweb/dist/index.html; then
	report_fail "internal/api/hubweb/dist/index.html is no longer gitignored"
fi

# 5. Required Fireworks Nexus + plan oracle tests and TLA+ specs must be tracked (repo convention)
required_tracked=(
	specs/fireworks_catalog_refresh.tla
	specs/fireworks_catalog_refresh.cfg
	specs/nexus_contract_catalog.tla
	specs/nexus_contract_catalog.cfg
	internal/api/handlers/management/hub_fireworks_keys_default_oracle_test.go
	internal/api/handlers/management/hub_fireworks_keys_nexus_contract_oracle_test.go
	internal/api/handlers/management/hub_fireworks_keys_nexus_oracle_test.go
	internal/api/handlers/management/hub_fireworks_keys_region_oracle_test.go
	internal/api/handlers/management/hub_fireworks_usage_oracle_test.go
	internal/api/server_hub_plan_metadata_oracle_test.go
	internal/api/server_hub_plan_savings_oracle_test.go
	internal/config/fireworks_nexus_docs_oracle_test.go
	internal/config/fireworks_nexus_example_oracle_test.go
	internal/runtime/executor/fireworks_nexus_oracle_test.go
	sdk/cliproxy/fireworks_nexus_oracle_test.go
	sdk/cliproxy/fireworks_nexus_runtime_oracle_test.go
	sdk/cliproxy/fireworks_nexus_security_oracle_test.go
	sdk/cliproxy/nexus_contract_oracle_test.go
	web/hub/lib/fireworks-usage.oracle.test.ts
	web/hub/lib/fireworks-nexus.oracle.test.ts
	web/hub/lib/fireworks-nexus-default.oracle.test.ts
	web/hub/lib/nexus-contract.oracle.test.ts
	web/hub/lib/savings.oracle.test.ts
	web/hub/lib/subscription-estimates.oracle.test.ts
)
for path in "${required_tracked[@]}"; do
	if ! git ls-files --error-unmatch "$path" >/dev/null 2>&1; then
		report_fail "expected repo-convention file is untracked: $path"
	fi
done

# 6. Deploy scripts pass bash syntax checks
for script in deploy/hub/deploy.sh deploy/hub/auto-deploy.sh deploy/hub/verify-web-build.sh; do
	if ! bash -n "$script"; then
		report_fail "bash syntax check failed: $script"
	fi
done

if ((fail != 0)); then
	exit 1
fi

echo "verify-nexus-release ok: tree formatted, no TLC traces, coupled files/oracles/specs tracked, dist ignored"
