#!/usr/bin/env bash
# Runs the live scenarios that E2E_SELECTOR picks, with Chainsaw. `make e2e`
# calls it. IT SPENDS MONEY.
#
# Beside them goes the NodePool in test/e2e/common/nodepool.yaml, for nodes
# that only VKE's own pods need. It is removed at the end, and its nodes with
# it, however the scenarios end. The GPU and overlay scenarios run without
# it: they run one at a time, and one of them has a pod it would take.
#
# Needs:    VULTR_API_KEY, VKE_CLUSTER_ID, KUBECONFIG, and CHAINSAW, the
#           command that starts Chainsaw
# Optional: E2E_SELECTOR         default all=true
#           E2E_VKE_PODS_LIMIT   seconds for that NodePool's nodes to go
#                                (default 900)
set -euo pipefail
: "${VULTR_API_KEY:?must be set; see test/e2e/README.md}" "${VKE_CLUSTER_ID:?must be set; see test/e2e/README.md}" "${CHAINSAW:?must be set}"
root=$(cd "$(dirname "$0")/../.." && pwd)
selector=${E2E_SELECTOR:-all=true}
cd "$root"
mkdir -p reports

finish() {
  status=$?
  trap - EXIT
  trap '' INT TERM
  kubectl delete nodepools.karpenter.sh e2e-vke-pods --ignore-not-found --wait=false || true
  if ! hack/e2e/pools.py --nodepool e2e-vke-pods --expect 0 --wait "${E2E_VKE_PODS_LIMIT:-900}"; then
    echo "A NODE MAY BE LEFT, AND BILLS BY THE HOUR. Run hack/e2e/down.sh when the run is over." >&2
    [ "$status" -ne 0 ] || status=1
  fi
  exit "$status"
}
# CHAINSAW is a command with arguments.
read -ra run <<<"$CHAINSAW test test/e2e --config .chainsaw.yaml --selector"
case "$selector" in
  *gpu* | *overlay*)
    # One may be left of a run that was killed.
    kubectl delete nodepools.karpenter.sh e2e-vke-pods --ignore-not-found --wait=false
    exec "${run[@]}" "$selector"
    ;;
esac
kubectl apply -f test/e2e/common/nodepool.yaml
trap finish EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
"${run[@]}" "$selector"
