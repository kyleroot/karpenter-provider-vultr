#!/usr/bin/env bash
# Removes what hack/e2e/up.sh and the tests created: Karpenter's nodes first,
# then the cluster, then anything the test cluster left in the account.
# Safe to run twice, and after a failed up.sh.
set -uo pipefail
: "${VULTR_API_KEY:?must be set}"
root=$(cd "$(dirname "$0")/../.." && pwd)
state=${E2E_STATE_DIR:-$HOME/.local/state/karpenter-e2e}
label=${E2E_LABEL:-karpenter-test-e2e}
export KUBECONFIG="$state/kubeconfig"

if [ -s "$KUBECONFIG" ] && kubectl get nodes >/dev/null 2>&1; then
  echo "deleting Karpenter's NodePools and waiting for their nodes to go"
  kubectl delete nodepools.karpenter.sh --all --wait=false
  for _ in $(seq 1 90); do
    [ -z "$(kubectl get nodeclaims.karpenter.sh --no-headers 2>/dev/null)" ] && break
    sleep 10
  done
  kubectl delete pvc --all -n default --wait=false >/dev/null 2>&1
fi

if [ -f "$state/terraform.tfstate" ]; then
  terraform -chdir="$root/hack/test-cluster" destroy -input=false -auto-approve \
    -state="$state/terraform.tfstate" -var "label=$label" -var "kubeconfig_path=$state/kubeconfig"
fi

# Whatever happened above, make sure nothing with the test label is left.
exec "$root/hack/cleanup-account.py" --prefix "$label" --delete
