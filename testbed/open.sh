#!/usr/bin/env bash
# Make Grafana and Mimir reachable from this computer until Ctrl+C.
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

require kubectl
require_running
forward grafana grafana 3000 80
forward mimir mimir 8080 8080

cat <<MSG
Grafana  http://localhost:3000   user: admin   password: $(kubectl -n grafana get secret grafana -o jsonpath='{.data.admin-password}' | base64 -d)
Mimir    http://localhost:8080   tenant: $TENANT

Leave this running and, in another terminal, in the project folder:

  make build
  GRAFANA_TOKEN_FILE=testbed/.state/grafana-token ./bin/seriesprune analyze \\
    --grafana-url http://localhost:3000 \\
    --mimir-url http://localhost:8080/prometheus --tenant $TENANT

Ctrl+C to stop.
MSG
wait
