#!/usr/bin/env bash
# Runs the backend e2e suite (e2e/backend/*_test.go) against the local docker
# clusters by overlaying the test files into the kafkalet root package.
#
#   e2e/scripts/run-backend-tests.sh                    # full suite
#   e2e/scripts/run-backend-tests.sh -run 'TestE2E_Connect'
#   KEYCHAIN=none e2e/scripts/run-backend-tests.sh -run TestE2E_SecretFileStore
#
# Isolation:
#   HOME is a throw-away sandbox under e2e/results/tmp/, so the app's config dir
#   (~/Library/Application Support/kafkalet) is never the real one.
#   KEYCHAIN=real (default, macOS): the sandbox symlinks ~/Library/Keychains so the
#     app's secrets go to the real login keychain, as they would for a user. Every
#     entry the suite creates is deleted again in TestMain.
#   KEYCHAIN=none: no keychain in the sandbox -> the app falls back to its
#     encrypted file store (secrets.enc).
set -euo pipefail

E2E="$(cd "$(dirname "$0")/.." && pwd)"
REPO="$(cd "$E2E/.." && pwd)"
RESULTS="$E2E/results"
KEYCHAIN="${KEYCHAIN:-real}"
mkdir -p "$RESULTS/tmp"

# Keep the real Go caches before HOME changes (otherwise every run is a cold build).
export GOCACHE="$(go env GOCACHE)" GOMODCACHE="$(go env GOMODCACHE)" GOPATH="$(go env GOPATH)"

SANDBOX="$(mktemp -d "$RESULTS/tmp/home.XXXXXX")"
mkdir -p "$SANDBOX/Library"
if [[ "$KEYCHAIN" == "real" && "$(uname)" == "Darwin" ]]; then
  ln -s "$HOME/Library/Keychains" "$SANDBOX/Library/Keychains"
fi

# frontend/dist must exist for main.go's //go:embed (any wails build creates it).
if [[ ! -d "$REPO/frontend/dist" ]]; then
  echo "frontend/dist missing: run 'wails build' once first" >&2
  exit 1
fi

OVERLAY="$RESULTS/tmp/overlay.json"
{
  echo '{"Replace":{'
  first=1
  for f in "$E2E"/backend/*_test.go; do
    [[ $first -eq 1 ]] || echo ','
    first=0
    printf '"%s/zz_e2e_%s":"%s"' "$REPO" "$(basename "$f")" "$f"
  done
  echo '}}'
} > "$OVERLAY"

echo "sandbox HOME: $SANDBOX (keychain: $KEYCHAIN)"
cd "$REPO"
set +e
HOME="$SANDBOX" KAFKALET_E2E=1 KAFKALET_E2E_HOME="$SANDBOX" KAFKALET_E2E_RESULTS="$RESULTS" \
  KAFKALET_E2E_KEYCHAIN="$KEYCHAIN" \
  go test -tags e2e -overlay "$OVERLAY" -count=1 -timeout 30m -v "$@" . 2>&1
rc=$?
set -e
echo "sandbox kept for inspection: $SANDBOX"
exit $rc
