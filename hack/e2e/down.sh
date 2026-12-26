#!/usr/bin/env bash
# Removes what hack/e2e/up.sh and the tests created: Karpenter's nodes first,
# then the cluster, then anything the test cluster left in the account.
# Safe to run twice, and after a failed up.sh.
#
# Every wait has a limit. If something cannot be removed, such as a node pool
# that never became active, it says what is left and exits with an error.
#
# Needs:    VULTR_API_KEY
# Optional: E2E_STATE_DIR, E2E_LABEL   as for up.sh
#           E2E_DRAIN_LIMIT     seconds for Karpenter's nodes to go
#                               (default 900)
#           E2E_VOLUME_LIMIT    seconds after that for volumes and load
#                               balancers to go (default 300)
#           E2E_DESTROY_LIMIT   seconds for terraform destroy (default 600)
#           E2E_CLEANUP_LIMIT   seconds to keep trying to delete what is
#                               left after that (default 600)
set -uo pipefail
: "${VULTR_API_KEY:?must be set}"
root=$(cd "$(dirname "$0")/../.." && pwd)
state=${E2E_STATE_DIR:-$HOME/.local/state/karpenter-e2e}
label=${E2E_LABEL:-karpenter-test-e2e}
drain_limit=${E2E_DRAIN_LIMIT:-900}
volume_limit=${E2E_VOLUME_LIMIT:-300}
destroy_limit=${E2E_DESTROY_LIMIT:-600}
cleanup_limit=${E2E_CLEANUP_LIMIT:-600}
export KUBECONFIG="$state/kubeconfig"

# kubectl waits for ever for a server that does not answer.
k() { kubectl --request-timeout=30s "$@"; }

# True only when the cluster answers that there is no NodeClaim. A failed
# request is not that answer, unless Karpenter was never installed.
drained() {
  local crd left
  crd=$(k get crd nodeclaims.karpenter.sh --ignore-not-found -o name 2>/dev/null) && [ -z "$crd" ] && return 0
  left=$(k get nodeclaims.karpenter.sh --no-headers 2>/dev/null) && [ -z "$left" ]
}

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

if [ -s "$KUBECONFIG" ] && k get nodes >/dev/null 2>&1; then
  # What a test that was cut short left in the default namespace. A volume or
  # a load balancer is a Vultr resource of its own that outlives the cluster
  # and goes on billing, and only the cluster's own controllers delete it: so
  # it has to go while the cluster is still there.
  k delete deployments.apps --all -n default --wait=false
  k get services -n default -o jsonpath='{range .items[?(@.spec.type=="LoadBalancer")]}{.metadata.name}{"\n"}{end}' |
    while read -r service; do k delete service "$service" -n default --wait=false </dev/null; done
  k delete pvc --all -n default --wait=false

  echo "deleting Karpenter's NodePools and waiting for their nodes to go"
  k delete nodepools.karpenter.sh --all --wait=false
  deadline=$((SECONDS + drain_limit)) gone=yes
  until drained; do
    if [ "$SECONDS" -ge "$deadline" ]; then
      gone=no
      break
    fi
    sleep 10
  done
  if [ "$gone" = no ]; then
    echo
    echo "STILL THERE after $drain_limit seconds. These NodeClaims have not gone:"
    k get nodeclaims.karpenter.sh -o custom-columns='NAME:.metadata.name,NODEPOOL:.metadata.labels.karpenter\.sh/nodepool,PROVIDER-ID:.status.providerID,DELETING-SINCE:.metadata.deletionTimestamp'
    if [ -n "$cluster_id" ]; then
      echo "and these are Karpenter's node pools on VKE:"
      VKE_CLUSTER_ID="$cluster_id" "$root/hack/e2e/pools.py" --list
    fi
    echo "Going on to destroy the cluster. That fails while a node pool is not active."
    echo
  fi

  # What is still there, or that the cluster did not say.
  billing() {
    k get pv --no-headers -o custom-columns='KIND:.kind,VOLUME:.spec.csi.volumeHandle,CLAIM:.spec.claimRef.name' 2>/dev/null ||
      echo "(the cluster did not answer about volumes)"
    k get services -A -o jsonpath='{range .items[?(@.spec.type=="LoadBalancer")]}{.kind}{" "}{.metadata.name}{"\n"}{end}' 2>/dev/null ||
      echo "(the cluster did not answer about load balancers)"
  }
  deadline=$((SECONDS + volume_limit))
  while left=$(billing) && [ -n "$left" ] && [ "$SECONDS" -lt "$deadline" ]; do
    sleep 10
  done
  if [ -n "$left" ]; then
    echo
    echo "STILL THERE after $volume_limit seconds. These volumes and load balancers may outlive the cluster and keep billing:"
    echo "$left"
    echo "Look for them in the account once the cluster is gone: hack/cleanup-account.py --everything lists them."
    echo
  fi
fi

if [ -f "$state/terraform.tfstate" ]; then
  [ -s "$KUBECONFIG" ] && cp -p "$KUBECONFIG" "$state/kubeconfig.keep"
  limit=()
  if command -v timeout >/dev/null; then
    limit=(timeout --foreground --signal=INT --kill-after=120 "$destroy_limit")
  else
    echo "timeout (GNU coreutils) is not installed: terraform destroy runs without a limit"
  fi
  if ${limit[@]+"${limit[@]}"} terraform -chdir="$root/hack/test-cluster" destroy -input=false -auto-approve \
    -state="$state/terraform.tfstate" -var "label=$label" -var "kubeconfig_path=$state/kubeconfig"; then
    rm -f "$state/kubeconfig.keep"
  else
    echo
    echo "terraform destroy FAILED or took more than $destroy_limit seconds; the cluster may still exist."
    if [ ! -s "$KUBECONFIG" ] && [ -s "$state/kubeconfig.keep" ]; then
      cp -p "$state/kubeconfig.keep" "$KUBECONFIG"
      echo "Its kubeconfig was put back at $KUBECONFIG."
    fi
  fi
fi

# Whatever happened above, make sure nothing with the test label is left. If
# the cluster cannot be deleted, this deletes its active node pools, so that
# nothing bills, and says what is in the way.
#
# The private network VKE made for the cluster is only known by the cluster's
# id, which Terraform forgets with the cluster. It is kept in a file until
# nothing is left, so that a second run can still find the network.
if [ -n "$cluster_id" ]; then
  echo "$cluster_id" >"$state/cluster-id"
elif [ -s "$state/cluster-id" ]; then
  cluster_id=$(cat "$state/cluster-id")
fi
network=()
if [[ $cluster_id =~ ^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$ ]]; then
  network=(--network-of "$cluster_id")
else
  echo "The cluster's id is not known, so a network that VKE made for it would stay: look for VKE-Network- in the account."
fi
"$root/hack/cleanup-account.py" --prefix "$label" ${network[@]+"${network[@]}"} --delete --wait "$cleanup_limit" || exit
rm -f "$state/cluster-id"
