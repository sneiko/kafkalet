#!/usr/bin/env bash
# Removes every keychain secret the UI run may have created: the profiles still in
# the sandbox profiles.json plus every snapshot the Playwright suite took before
# deleting profiles (DeleteProfile leaves secrets behind, see REPORT.md).
set -euo pipefail
E2E="$(cd "$(dirname "$0")/.." && pwd)"
REPO="$(cd "$E2E/.." && pwd)"
CFG="$E2E/results/tmp/ui-home/Library/Application Support/kafkalet"
shopt -s nullglob
files=("$CFG/profiles.json" "$E2E"/results/tmp/ui-profiles-*.json)
cd "$REPO"
go run ./e2e/cmd/keychain-cleanup "${files[@]}"
