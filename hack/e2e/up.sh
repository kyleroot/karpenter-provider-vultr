#!/usr/bin/env bash
# Creates a VKE cluster for the end-to-end suite and installs the chart on
# it. THIS SPENDS MONEY until hack/e2e/down.sh has run. See test/e2e/README.md.
# If a step fails or takes too long, it stops, lists what is on the account
# under the cluster's name, and exits with an error. It deletes nothing.
#
# Needs:    VULTR_API_KEY; GNU timeout (coreutils)
# Optional: E2E_STATE_DIR       where Terraform state and the kubeconfig go
#                               (default ~/.local/state/karpenter-e2e)
#           E2E_LABEL           cluster name (default karpenter-test-e2e)
#           E2E_REGION          Vultr region (default ewr)
#           E2E_PRIVATE_NODES   false for a system node with a public address
#                               and no NAT Gateway (default true)
#           E2E_IMAGE_TAG       controller image tag (default sha-<commit>, the
#                               tag the image workflow gives the checked-out
#                               commit)
#           E2E_KUBERNETES      VKE version: a minor such as v1.36, for its
#                               newest patch, or a full version such as
#                               v1.37.4+1 (default v1.36, the minor last
#                               tested live)
#           E2E_APPLY_LIMIT     seconds for terraform apply (default 1800)
#           E2E_POOL_LIMIT      seconds for the system node pool to become
#                               active after that (default 900)
#           E2E_NODE_LIMIT      seconds for its node to register, and again
#                               for it to be Ready (default 900)
#           GHCR_USERNAME, GHCR_TOKEN   a login to pull the image with; not
#                               needed, since the image is public
set -euo pipefail
: "${VULTR_API_KEY:?must be set}"
root=$(cd "$(dirname "$0")/../.." && pwd)
state=${E2E_STATE_DIR:-$HOME/.local/state/karpenter-e2e}
label=${E2E_LABEL:-karpenter-test-e2e}
private=${E2E_PRIVATE_NODES:-true}
tag=${E2E_IMAGE_TAG:-sha-$(git -C "$root" rev-parse HEAD | cut -c1-7)}
apply_limit=${E2E_APPLY_LIMIT:-1800}
pool_limit=${E2E_POOL_LIMIT:-900}
node_limit=${E2E_NODE_LIMIT:-900}
case "$private" in true|false) ;; *) echo "E2E_PRIVATE_NODES is true or false, not '$private'; nothing was created" >&2; exit 2 ;; esac
command -v timeout >/dev/null || { echo "timeout (GNU coreutils) is needed; nothing was created" >&2; exit 2; }
helm=${HELM:-$(command -v helm || echo "go run helm.sh/helm/v3/cmd/helm@v3.19.0")}
mkdir -p "$state" && chmod 700 "$state"
# Without these two, down.sh would go for the cluster with the default name.
down=$(printf 'E2E_LABEL=%q E2E_STATE_DIR=%q hack/e2e/down.sh' "$label" "$state")

# Before anything is created: is there an image to run?
"$root/hack/e2e/image-exists.py" "ghcr.io/kyleroot/karpenter-provider-vultr:$tag"

tf=(terraform -chdir="$root/hack/test-cluster")
vars=(-state="$state/terraform.tfstate" -var "label=$label" -var "region=${E2E_REGION:-ewr}" -var "private_nodes=$private" -var "kubeconfig_path=$state/kubeconfig")
# Vultr retires VKE versions every few weeks; ask what is offered now.
version=$("$root/hack/vke-version.py" "${E2E_KUBERNETES:-v1.36}")
echo "creating cluster $label on VKE $version"
vars+=(-var "kubernetes_version=$version")
"${tf[@]}" init -input=false >/dev/null

# From here on something may exist and bill, so a failure says what does.
step="creating the cluster"
failed() {
  status=$?
  trap - EXIT INT TERM
  [ "$status" -eq 0 ] && exit 0
  {
    echo
    echo "BRING-UP FAILED while $step (exit status $status). On the account under the name $label:"
    "$root/hack/cleanup-account.py" --prefix "$label" 2>&1 || true
    echo
    echo "Anything listed above may be billing. Remove it with:"
    echo "  $down"
    echo "A node pool that is not active cannot be deleted, nor can its cluster; down.sh says so if it stays that way."
  } >&2
  exit "$status"
}
trap failed EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# The Vultr provider waits up to an hour for the cluster. An interrupt lets
# Terraform write its state before it stops; the kill is for when it does not.
applied=0
timeout --foreground --signal=INT --kill-after=120 "$apply_limit" \
  "${tf[@]}" apply -input=false -auto-approve "${vars[@]}" || applied=$?
if [ "$applied" -ne 0 ]; then
  case "$applied" in 124|137) echo "terraform apply was stopped after $apply_limit seconds" >&2 ;; esac
  exit "$applied"
fi
cluster_id=$("${tf[@]}" output -state="$state/terraform.tfstate" -raw cluster_id)
if [ "$private" = true ]; then
  address=$("${tf[@]}" output -state="$state/terraform.tfstate" -raw outbound_address)
  monthly=$("${tf[@]}" output -state="$state/terraform.tfstate" -raw nat_gateway_monthly)
  echo "The nodes call out from $address, through a NAT Gateway for which Vultr states \$$monthly a month."
  echo "The API key's access control list has to admit that address, or the controller cannot start its work."
fi
export KUBECONFIG="$state/kubeconfig"

# A pool that never becomes active blocks the teardown, so VKE's own view of
# it is checked, before the cluster's.
step="waiting for the cluster's node pools to become active"
echo "$step"
VKE_CLUSTER_ID="$cluster_id" "$root/hack/e2e/pools.py" --wait-active --wait "$pool_limit"

step="waiting for the system node"
echo "$step"
deadline=$((SECONDS + node_limit))
until kubectl --request-timeout=30s get nodes --no-headers 2>/dev/null | grep -q .; do
  if [ "$SECONDS" -ge "$deadline" ]; then
    echo "no node registered in $node_limit seconds, though its node pool is active" >&2
    exit 1
  fi
  sleep 10
done
kubectl wait --for=condition=Ready nodes --all --timeout="${node_limit}s"

step="installing the chart"
kubectl create namespace karpenter --dry-run=client -o yaml | kubectl apply -f -
kubectl -n karpenter create secret generic vultr-api-key --from-literal=api-key="$VULTR_API_KEY" --dry-run=client -o yaml | kubectl apply -f -
pull=()
if [ -n "${GHCR_TOKEN:-}" ]; then
  kubectl -n karpenter create secret docker-registry ghcr --docker-server=ghcr.io \
    --docker-username="${GHCR_USERNAME:?needed with GHCR_TOKEN}" --docker-password="$GHCR_TOKEN" --dry-run=client -o yaml | kubectl apply -f -
  pull=(--set "imagePullSecrets[0].name=ghcr")
fi

# One system node, so one replica: the chart's two refuse to share a node.
$helm upgrade --install karpenter "$root/charts/karpenter-provider-vultr" --namespace karpenter \
  --set vultr.clusterID="$cluster_id" --set vultr.apiKey.existingSecret=vultr-api-key \
  --set controller.image.tag="$tag" --set replicas=1 "${pull[@]}" --wait --timeout 10m
kubectl apply -f "$root/test/e2e/common/nodeclass.yaml"
kubectl wait --for=condition=Ready vultrnodeclass/e2e --timeout=2m

cat <<MSG

Cluster $label is up and billing. For the tests:
  export KUBECONFIG=$state/kubeconfig
  export VKE_CLUSTER_ID=$cluster_id
  make e2e
Then, and no other way, so that it is this cluster that goes:
  $down
MSG
if [ -n "${GITHUB_ENV:-}" ]; then
  { echo "KUBECONFIG=$state/kubeconfig"; echo "VKE_CLUSTER_ID=$cluster_id"; } >> "$GITHUB_ENV"
fi
