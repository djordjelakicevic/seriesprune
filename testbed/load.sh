#!/usr/bin/env bash
# Fill the testbed with public example data: the kube-prometheus dashboards go
# to Grafana, its rules to Mimir. Also creates the read-only Grafana token that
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

# A service account is a Grafana user for programs. Viewer can only read.
log "read-only Grafana token -> $GRAFANA_TOKEN_FILE"
GRAFANA_PORT=18082
forward grafana grafana "$GRAFANA_PORT" 80
password="$(kubectl -n grafana get secret grafana -o jsonpath='{.data.admin-password}' | base64 -d)"
api() { # method path [json]; the password goes through stdin, not the command line
  curl -sS --fail-with-body -K - -X "$1" -H "Content-Type: application/json" ${3:+--data "$3"} \
    "http://localhost:$GRAFANA_PORT/api/$2" <<<"user = \"admin:$password\""
}
field() { python3 -I -c 'import json,sys; print(json.load(sys.stdin)[sys.argv[1]])' "$1"; }
api GET "serviceaccounts/search?query=seriesprune" |
  python3 -I -c 'import json,sys; [print(a["id"]) for a in json.load(sys.stdin)["serviceAccounts"]]' |
  while read -r id; do api DELETE "serviceaccounts/$id" >/dev/null </dev/null; done
id="$(api POST serviceaccounts '{"name":"seriesprune","role":"Viewer"}' | field id)"
(umask 077 && api POST "serviceaccounts/$id/tokens" '{"name":"seriesprune"}' | field key >"$GRAFANA_TOKEN_FILE")
share_state
