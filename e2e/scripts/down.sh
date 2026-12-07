#!/usr/bin/env bash
# Stop and remove ONLY the kafkalet-e2e compose project (containers + its network).
# Other docker containers on this machine are never touched.
set -euo pipefail
E2E="$(cd "$(dirname "$0")/.." && pwd)"
docker compose -p kafkalet-e2e -f "$E2E/docker-compose.yml" \
  --profile plain --profile scram --profile tls down --remove-orphans
