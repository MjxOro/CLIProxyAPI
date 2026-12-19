#!/usr/bin/env bash
# Verifies the deploy hook rebuilds web/hub before any container work and aborts
# immediately when that build fails, leaving the active slot untouched.
#
# Usage: deploy/hub/verify-web-build.sh
set -euo pipefail

repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

# deploy.sh resolves `here` from its own path and expects .env + allowed-emails.txt beside it.
mkdir -p "$tmp/deploy/hub" "$tmp/bin"
cp "$repo/deploy/hub/deploy.sh" "$tmp/deploy/hub/deploy.sh"
touch "$tmp/deploy/hub/.env" "$tmp/deploy/hub/allowed-emails.txt"

log="$tmp/docker.log"
cat >"$tmp/bin/docker" <<EOF
#!/usr/bin/env bash
printf '%s\n' "\$*" >>"$log"
if [[ \$1 == build && \$* == *"--target web"* ]]; then
  echo "simulated web build failure" >&2
  exit 42
fi
exit 0
EOF
chmod +x "$tmp/bin/docker"

set +e
PATH="$tmp/bin:$PATH" HUB_SOURCE_DIR="$repo" bash "$tmp/deploy/hub/deploy.sh" >"$tmp/out.log" 2>&1
status=$?
set -e

if [[ $status -eq 0 ]]; then
  echo "FAIL: deploy.sh succeeded despite a failing web build" >&2
  cat "$tmp/out.log" >&2
  exit 1
fi
if ! grep -q -- "build --target web" "$log"; then
  echo "FAIL: deploy.sh did not run the web/hub build stage" >&2
  cat "$log" >&2
  exit 1
fi
if grep -qE "compose .*build|compose .*up|docker tag" "$log"; then
  echo "FAIL: deploy.sh continued past a failed web build" >&2
  cat "$log" >&2
  exit 1
fi

# The web stage must be the first docker build command, so its failure precedes the Go build.
first_build="$(grep -n 'build' "$log" | head -n1)"
if [[ $first_build != *"--target web"* ]]; then
  echo "FAIL: first docker build was not the web stage: $first_build" >&2
  exit 1
fi

# Also verify the real deploy script unconditionally invokes the web stage on success paths.
if ! grep -q 'docker build --target web' "$repo/deploy/hub/deploy.sh"; then
  echo "FAIL: deploy.sh is missing the unconditional web build" >&2
  exit 1
fi

echo "verify-web-build ok: deploy aborts on failing web build before any container work"
