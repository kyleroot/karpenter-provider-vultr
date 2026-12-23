#!/usr/bin/env bash
# Creates a VKE cluster for the end-to-end suite and installs the chart on
# it. THIS SPENDS MONEY until hack/e2e/down.sh has run. See test/e2e/README.md.
#
# Needs:    VULTR_API_KEY
# Optional: E2E_STATE_DIR       where Terraform state and the kubeconfig go
#                               (default ~/.local/state/karpenter-e2e)
#           E2E_LABEL           cluster name (default karpenter-test-e2e)
#           E2E_IMAGE_TAG       controller image tag (default dev)
#           E2E_KUBERNETES      VKE version: a minor such as v1.36, for its
#                               newest patch, or a full version such as
#                               v1.37.4+1 (default v1.36, the minor last
#                               tested live)
#           GHCR_USERNAME, GHCR_TOKEN   to pull the image while it is private
set -euo pipefail
: "${VULTR_API_KEY:?must be set}"
root=$(cd "$(dirname "$0")/../.." && pwd)
state=${E2E_STATE_DIR:-$HOME/.local/state/karpenter-e2e}
label=${E2E_LABEL:-karpenter-test-e2e}
tag=${E2E_IMAGE_TAG:-dev}
helm=${HELM:-$(command -v helm || echo "go run helm.sh/helm/v3/cmd/helm@v3.19.0")}
mkdir -p "$state" && chmod 700 "$state"

tf=(terraform -chdir="$root/hack/test-cluster")
vars=(-state="$state/terraform.tfstate" -var "label=$label" -var "kubeconfig_path=$state/kubeconfig")
# Vultr retires VKE versions every few weeks; ask what is offered now.
version=$("$root/hack/vke-version.py" "${E2E_KUBERNETES:-v1.36}")
echo "creating cluster $label on VKE $version"
vars+=(-var "kubernetes_version=$version")
"${tf[@]}" init -input=false >/dev/null
"${tf[@]}" apply -input=false -auto-approve "${vars[@]}"
cluster_id=$("${tf[@]}" output -state="$state/terraform.tfstate" -raw cluster_id)
export KUBECONFIG="$state/kubeconfig"

echo "waiting for the system node"
for _ in $(seq 1 90); do
  kubectl get nodes --no-headers 2>/dev/null | grep -q . && break
  sleep 10
done
kubectl wait --for=condition=Ready nodes --all --timeout=15m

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
Then: hack/e2e/down.sh
MSG
if [ -n "${GITHUB_ENV:-}" ]; then
  { echo "KUBECONFIG=$state/kubeconfig"; echo "VKE_CLUSTER_ID=$cluster_id"; } >> "$GITHUB_ENV"
fi
