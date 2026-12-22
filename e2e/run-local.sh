#!/usr/bin/env bash
# Run one Playwright regression spec locally with Chromium (E2E_PROJECT=webkit for WebKit).
#
#   e2e/run-local.sh e2e/regression/git_like_sync.spec.mjs [extra playwright args]
#
# Installs the e2e dependencies and Chromium when missing, builds the wasm apps and
# the sync server (e2e/build.mjs), then runs the spec on ports that avoid the
# dev-server defaults. Override with E2E_PORT / E2E_RPC_PORT / E2E_WORKERS /
# E2E_SKIP_BUILD=1 (reuse the last build) / E2E_RETRIES.
set -euo pipefail

if [ $# -lt 1 ]; then
  echo "usage: $0 <spec path> [playwright args...]" >&2
  exit 2
fi

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
spec="$1"; shift
# Accept paths relative to the repo root, to e2e/, or absolute.
case "$spec" in
  /*) ;;
  e2e/*) spec="$root/$spec" ;;
  *) spec="$root/e2e/$spec" ;;
esac
[ -f "$spec" ] || { echo "spec not found: $spec" >&2; exit 2; }
spec_rel="${spec#"$root/e2e/"}"
spec_rel="${spec_rel#regression/}"

port_busy() { lsof -nP -iTCP:"$1" -sTCP:LISTEN >/dev/null 2>&1; }
export E2E_PORT="${E2E_PORT:-18099}"
export E2E_RPC_PORT="${E2E_RPC_PORT:-18198}"
for p in "$E2E_PORT" "$E2E_RPC_PORT"; do
  if port_busy "$p"; then echo "port $p is already in use; set E2E_PORT / E2E_RPC_PORT" >&2; exit 1; fi
done

cd "$root/e2e"
[ -d node_modules/@playwright/test ] || npm ci
project="${E2E_PROJECT:-chromium}"
npx playwright install "$project"

if [ -z "${E2E_SKIP_BUILD:-}" ]; then
  node build.mjs
fi

# The build is done; stop globalSetup from rebuilding it. Force the bundled
# Chromium, and keep retries at zero so a failure reports its first assertion.
export E2E_SKIP_BUILD=1
export E2E_CHANNEL=chromium
export E2E_WORKERS="${E2E_WORKERS:-1}"
export E2E_RETRIES="${E2E_RETRIES:-0}"
exec npx playwright test --project="$project" "regression/$spec_rel" "$@"
