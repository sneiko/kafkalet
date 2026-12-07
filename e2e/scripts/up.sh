#!/usr/bin/env bash
# Bring up the e2e clusters (default: all profiles) and seed them.
#   e2e/scripts/up.sh                 # plain + scram + tls, then seed
#   e2e/scripts/up.sh plain           # only the 3-broker cluster + schema registry
#   SKIP_SEED=1 e2e/scripts/up.sh     # start without seeding
set -euo pipefail
E2E="$(cd "$(dirname "$0")/.." && pwd)"
REPO="$(cd "$E2E/.." && pwd)"
PROFILES=("${@:-plain scram tls}")
read -r -a PROFILES <<<"${PROFILES[*]}"

if [[ " ${PROFILES[*]} " == *" tls "* && ! -f "$E2E/certs/out/broker.p12" ]]; then
  "$E2E/certs/gen-certs.sh"
fi

args=()
for p in "${PROFILES[@]}"; do args+=(--profile "$p"); done
docker compose -p kafkalet-e2e -f "$E2E/docker-compose.yml" "${args[@]}" up -d --wait

if [[ -z "${SKIP_SEED:-}" ]]; then
  "$E2E/scripts/seed.sh" "$(IFS=,; echo "${PROFILES[*]}")"
fi
