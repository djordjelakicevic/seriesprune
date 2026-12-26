#!/usr/bin/env bash
# Make Grafana, Mimir and Loki reachable from this computer until Ctrl+C.
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

require kubectl
require_running
forward grafana grafana 3000 80
forward mimir mimir 8080 8080
forward loki loki 3100 3100

cat <<MSG
Grafana  http://localhost:3000   user: admin   password: $(kubectl -n grafana get secret grafana -o jsonpath='{.data.admin-password}' | base64 -d)
Mimir    http://localhost:8080   tenant: $TENANT
Loki     http://localhost:3100   tenant: $TENANT

Leave this running and, in another terminal, in the project folder:

  make build
  GRAFANA_TOKEN_FILE=testbed/.state/grafana-token ./bin/seriesprune analyze \\
    --grafana-url http://localhost:3000 \\
    --mimir-url http://localhost:8080/prometheus --tenant $TENANT \\
    --loki-url http://localhost:3100 --loki-tenant $TENANT \\
    --loki-selector '{k8s_namespace_name="mimir"}'

Use "recommend" instead of "analyze" for a report of what can be removed. With
"recommend ... --format json > report.json", "generate report.json" makes config of it.

Ctrl+C to stop.
MSG
wait
