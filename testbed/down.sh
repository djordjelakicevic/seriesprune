#!/usr/bin/env bash
# Delete the testbed cluster and its local state. Touches nothing else.
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

require docker kind
require_docker
if cluster_exists; then
  log "deleting kind cluster $CLUSTER"
  kind delete cluster --name "$CLUSTER" --kubeconfig "$KUBECONFIG"
else
  log "no kind cluster named $CLUSTER"
fi
rm -rf "$STATE_DIR"
