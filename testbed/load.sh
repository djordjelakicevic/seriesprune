#!/usr/bin/env bash
# Fill the testbed with public example data: the kube-prometheus dashboards go
# to Grafana, its rules to Mimir. Also adds an example alert to Grafana, runs a
# query that no dashboard or rule contains, and creates the read-only Grafana token that
# seriesprune uses. Safe to re-run.
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

require kubectl curl python3
require_running

DIR="$STATE_DIR/kube-prometheus-$KUBE_PROMETHEUS_VERSION"
URL="https://raw.githubusercontent.com/prometheus-operator/kube-prometheus/$KUBE_PROMETHEUS_VERSION/manifests"
RULES=(alertmanager grafana kubePrometheus kubeStateMetrics kubernetesControlPlane nodeExporter prometheus prometheusOperator)

if [[ ! -d $DIR ]]; then
  log "downloading kube-prometheus $KUBE_PROMETHEUS_VERSION dashboards and rules"
  rm -rf "$DIR.tmp" && mkdir -p "$DIR.tmp"
  curl -sSfL "$URL/grafana-dashboardDefinitions.yaml" -o "$DIR.tmp/dashboards.yaml"
  for name in "${RULES[@]}"; do
    curl -sSfL "$URL/$name-prometheusRule.yaml" -o "$DIR.tmp/rules-$name.yaml"
  done
  mv "$DIR.tmp" "$DIR"
fi

# Grafana loads every ConfigMap that has this label (values/grafana.yaml).
log "dashboards -> Grafana"
sed 's/namespace: monitoring/namespace: grafana/' "$DIR/dashboards.yaml" |
  kubectl apply --server-side -f - >/dev/null
kubectl -n grafana label configmap -l app.kubernetes.io/part-of=kube-prometheus \
  grafana_dashboard=1 --overwrite >/dev/null

log "rules -> Mimir (tenant $TENANT)"
PORT=18081
forward mimir mimir "$PORT" 8080
for name in "${RULES[@]}"; do
  # kubectl turns the YAML into JSON; python prints one rule group per line.
  kubectl create --dry-run=client -o json -f "$DIR/rules-$name.yaml" |
    python3 -I -c 'import json,sys; [print(json.dumps(g)) for g in json.load(sys.stdin)["spec"]["groups"]]' |
    while IFS= read -r group; do
      curl -sS --fail-with-body -o /dev/null -H "X-Scope-OrgID: $TENANT" -H "Content-Type: application/yaml" \
        --data-binary "$group" "http://localhost:$PORT/prometheus/config/v1/rules/$name"
    done
done

log "a query by hand, for the query log"
curl -sS --fail-with-body -o /dev/null -G -H "X-Scope-OrgID: $TENANT" \
  --data-urlencode 'query=topk(3, sum by (user) (cortex_ingester_active_series))' \
  "http://localhost:$PORT/prometheus/api/v1/query"

# A service account is a Grafana user for programs. Viewer can only read.
GRAFANA_PORT=18082
forward grafana grafana "$GRAFANA_PORT" 80
password="$(kubectl -n grafana get secret grafana -o jsonpath='{.data.admin-password}' | base64 -d)"
api() { # method path [json]; the password goes through stdin, not the command line
  curl -sS --fail-with-body -K - -X "$1" -H "Content-Type: application/json" ${3:+--data "$3"} \
    "http://localhost:$GRAFANA_PORT/api/$2" <<<"user = \"admin:$password\""
}
log "example alert -> Grafana"
if ! api GET folders/examples >/dev/null 2>&1; then
  api POST folders '{"uid":"examples","title":"Examples"}' >/dev/null
fi
if ! api GET v1/provisioning/alert-rules/example-requests >/dev/null 2>&1; then
  api POST v1/provisioning/alert-rules '{
    "uid": "example-requests", "title": "Mimir gets no requests", "folderUID": "examples",
    "ruleGroup": "examples", "for": "5m", "noDataState": "NoData", "execErrState": "Error", "condition": "B",
    "data": [
      {"refId": "A", "datasourceUid": "mimir", "relativeTimeRange": {"from": 600, "to": 0},
       "model": {"refId": "A", "instant": true, "expr": "sum by (route) (rate(cortex_request_duration_seconds_count[5m]))"}},
      {"refId": "B", "datasourceUid": "__expr__",
       "model": {"refId": "B", "type": "threshold", "expression": "A", "conditions": [{"evaluator": {"type": "lt", "params": [0.001]}}]}}
    ]}' >/dev/null
fi

log "read-only Grafana token -> $GRAFANA_TOKEN_FILE"
field() { python3 -I -c 'import json,sys; print(json.load(sys.stdin)[sys.argv[1]])' "$1"; }
api GET "serviceaccounts/search?query=seriesprune" |
  python3 -I -c 'import json,sys; [print(a["id"]) for a in json.load(sys.stdin)["serviceAccounts"]]' |
  while read -r id; do api DELETE "serviceaccounts/$id" >/dev/null </dev/null; done
id="$(api POST serviceaccounts '{"name":"seriesprune","role":"Viewer"}' | field id)"
(umask 077 && api POST "serviceaccounts/$id/tokens" '{"name":"seriesprune"}' | field key >"$GRAFANA_TOKEN_FILE")
share_state
