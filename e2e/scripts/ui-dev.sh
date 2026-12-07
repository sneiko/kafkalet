#!/usr/bin/env bash
# Starts `wails dev` for the Playwright UI suite with a sandbox HOME, so the app's
# config dir is e2e/results/tmp/ui-home/Library/Application Support/kafkalet and
# never the real one. Secrets go to the real login keychain (symlinked), exactly as
# for a user; e2e/scripts/ui-cleanup.sh removes them afterwards.
#
#   e2e/scripts/ui-dev.sh            # foreground; dev server on http://localhost:34115
#
# Go 1.27 breaks the Wails v2.13 CLI's package loader, so the build is pinned to 1.25.5.
set -euo pipefail

E2E="$(cd "$(dirname "$0")/.." && pwd)"
REPO="$(cd "$E2E/.." && pwd)"
SANDBOX="$E2E/results/tmp/ui-home"

# Real tool caches/config, captured before HOME changes.
export GOCACHE="$(go env GOCACHE)" GOMODCACHE="$(go env GOMODCACHE)" GOPATH="$(go env GOPATH)"
export NPM_CONFIG_USERCONFIG="$HOME/.npmrc" npm_config_cache="$HOME/.npm"
export GOTOOLCHAIN="${GOTOOLCHAIN:-go1.25.5}"
WAILS="$(command -v wails || echo "$GOPATH/bin/wails")"

rm -rf "$SANDBOX"
mkdir -p "$SANDBOX/Library"
if [[ "$(uname)" == "Darwin" ]]; then
  ln -s "$HOME/Library/Keychains" "$SANDBOX/Library/Keychains"
fi

export HOME="$SANDBOX"
cd "$REPO"
exec "$WAILS" dev -loglevel Info
