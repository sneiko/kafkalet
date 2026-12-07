#!/usr/bin/env bash
# (Re)seed the e2e clusters. Idempotent: topics are deleted and recreated.
#   e2e/scripts/seed.sh              # plain,scram,tls
#   e2e/scripts/seed.sh plain
set -euo pipefail
REPO="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$REPO"
go run ./e2e/seed -clusters "${1:-plain,scram,tls}"
