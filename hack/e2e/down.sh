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

# Terraform deletes the kubeconfig before the cluster. If it then fails to
# delete the cluster, nothing could talk to the cluster any more, so a copy
# is kept until the cluster is known to be gone.
if [ ! -s "$KUBECONFIG" ] && [ -s "$state/kubeconfig.keep" ]; then
  cp -p "$state/kubeconfig.keep" "$KUBECONFIG"
fi

cluster_id=""
if [ -f "$state/terraform.tfstate" ]; then
  cluster_id=$(terraform -chdir="$root/hack/test-cluster" output -state="$state/terraform.tfstate" -raw cluster_id 2>/dev/null || true)
fi

if [ -s "$KUBECONFIG" ] && kubectl get nodes >/dev/null 2>&1; then
  echo "deleting Karpenter's NodePools and waiting for their nodes to go"
  kubectl delete nodepools.karpenter.sh --all --wait=false
  for _ in $(seq 1 90); do
    [ -z "$(kubectl get nodeclaims.karpenter.sh --no-headers 2>/dev/null)" ] && break
    sleep 10
  done
  if [ -n "$(kubectl get nodeclaims.karpenter.sh --no-headers 2>/dev/null)" ]; then
    echo
    echo "STILL THERE after 15 minutes. These NodeClaims have not gone:"
    kubectl get nodeclaims.karpenter.sh -o custom-columns='NAME:.metadata.name,NODEPOOL:.metadata.labels.karpenter\.sh/nodepool,PROVIDER-ID:.status.providerID,DELETING-SINCE:.metadata.deletionTimestamp'
    if [ -n "$cluster_id" ]; then
      echo "and these are Karpenter's node pools on VKE:"
      VKE_CLUSTER_ID="$cluster_id" "$root/hack/e2e/pools.py" --list
    fi
    echo "Going on to destroy the cluster. That fails while a node pool is not active."
    echo
  fi
  kubectl delete pvc --all -n default --wait=false >/dev/null 2>&1
fi

if [ -f "$state/terraform.tfstate" ]; then
  [ -s "$KUBECONFIG" ] && cp -p "$KUBECONFIG" "$state/kubeconfig.keep"
  if terraform -chdir="$root/hack/test-cluster" destroy -input=false -auto-approve \
    -state="$state/terraform.tfstate" -var "label=$label" -var "kubeconfig_path=$state/kubeconfig"; then
    rm -f "$state/kubeconfig.keep"
  else
    echo
    echo "terraform destroy FAILED; the cluster may still exist."
    if [ ! -s "$KUBECONFIG" ] && [ -s "$state/kubeconfig.keep" ]; then
      cp -p "$state/kubeconfig.keep" "$KUBECONFIG"
      echo "Its kubeconfig was put back at $KUBECONFIG."
    fi
  fi
fi

# Whatever happened above, make sure nothing with the test label is left. If
# the cluster cannot be deleted, this deletes its active node pools, so that
# nothing bills, and says what is in the way.
exec "$root/hack/cleanup-account.py" --prefix "$label" --delete
