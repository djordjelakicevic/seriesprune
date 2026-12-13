#!/usr/bin/env bash
# End-to-end check of the metrics pipeline:
#   ServiceMonitor -> Target Allocator -> agent -> gateway -> Mimir
# Passes when Mimir (tenant $TENANT) has `up` series for the scraped jobs.
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

require kubectl curl python3
cluster_exists || die "testbed is not running (make testbed-up)"

PORT=18080
kubectl -n mimir port-forward svc/mimir "$PORT:8080" >/dev/null 2>&1 &
PF=$!
trap 'kill $PF 2>/dev/null || true' EXIT
for _ in $(seq 20); do curl -sf "http://localhost:$PORT/ready" >/dev/null && break; sleep 1; done

query() {
  curl -sS --fail -H "X-Scope-OrgID: $TENANT" \
    --data-urlencode "query=$1" "http://localhost:$PORT/prometheus/api/v1/query"
}

# Scrape interval is 30s plus batching; allow a few minutes on a fresh cluster.
log "waiting for 'up' series in Mimir (tenant $TENANT)"
for i in $(seq 36); do
  jobs=$(query 'count by (job) (up == 1)' | python3 -c \
    'import json,sys; print(" ".join(sorted(r["metric"].get("job","?") for r in json.load(sys.stdin)["data"]["result"])))')
  if [[ -n $jobs ]]; then
    log "OK: targets up in Mimir: $jobs"
    total=$(query 'count({__name__=~".+"})' | python3 -c \
      'import json,sys; r=json.load(sys.stdin)["data"]["result"]; print(r[0]["value"][1] if r else 0)')
    log "active series for tenant $TENANT: $total"
    exit 0
  fi
  sleep 5
  ((i % 6 == 0)) && log "still waiting ($((i * 5))s)"
done
die "no 'up' series reached Mimir; check: kubectl -n otel logs deploy/agent-targetallocator; kubectl -n otel logs ds/agent-collector"
