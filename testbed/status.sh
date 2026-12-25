#!/usr/bin/env bash
# Show testbed pods and how to reach the UIs/APIs from your machine.
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

require kubectl
require_running

kubectl get pods -A -o wide | grep -Ev '^(kube-system|local-path-storage) ' || true

cat <<EOF

Use the testbed kubeconfig (never your default one):
  export KUBECONFIG=$KUBECONFIG

Grafana   kubectl -n grafana port-forward svc/grafana 3000:80        -> http://localhost:3000  (user: admin)
          password: kubectl -n grafana get secret grafana -o jsonpath='{.data.admin-password}' | base64 -d
Mimir     kubectl -n mimir port-forward svc/mimir 8080:8080          -> http://localhost:8080  (header X-Scope-OrgID: $TENANT)
Loki      kubectl -n loki port-forward svc/loki 3100:3100            -> http://localhost:3100  (header X-Scope-OrgID: $TENANT)
TA        kubectl -n otel port-forward svc/agent-targetallocator 8081:80 -> http://localhost:8081/jobs

Open Grafana and Mimir at once: make testbed-open
End-to-end check:               make testbed-smoke
EOF
