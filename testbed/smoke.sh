#!/usr/bin/env bash
# End-to-end check of both pipelines:
#   metrics: ServiceMonitor -> Target Allocator -> agent -> gateway -> Mimir
#   logs:    Mimir's log file -> logs collector -> Loki
# Passes when Mimir (tenant $TENANT) has `up` series for the scraped jobs.
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

require kubectl curl python3
require_running

PORT=18080
LOKI_PORT=18083
forward mimir mimir "$PORT" 8080
forward loki loki "$LOKI_PORT" 3100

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
    break
  fi
  sleep 5
  ((i % 6 == 0)) && log "still waiting ($((i * 5))s)"
done
[[ -n $jobs ]] || die "no 'up' series reached Mimir; check: kubectl -n otel logs deploy/agent-targetallocator; kubectl -n otel logs ds/agent-collector"

# The queries above must show up in Loki, because Mimir logs every query.
log "waiting for Mimir's query log in Loki"
for _ in $(seq 12); do
  lines=$(curl -sS --fail -G -H "X-Scope-OrgID: $TENANT" "http://localhost:$LOKI_PORT/loki/api/v1/query" \
    --data-urlencode 'query=sum(count_over_time({k8s_namespace_name="mimir"} |= "query stats" [1h]))' | python3 -I -c \
    'import json,sys; r=json.load(sys.stdin)["data"]["result"]; print(r[0]["value"][1] if r else 0)')
  if ((lines > 0)); then
    log "OK: $lines logged queries in Loki in the last hour"
    exit 0
  fi
  sleep 5
done
die "no query log reached Loki; check: kubectl -n otel logs ds/logs-collector"
