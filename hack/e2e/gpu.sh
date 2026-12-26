#!/usr/bin/env bash
# Runs the GPU scenario, test/e2e/gpu-scale-up-down, on a cluster that
# hack/e2e/up.sh made. THIS SPENDS MONEY: it launches one node with a GPU.
# See test/e2e/PLAN.md.
#
# It checks the price and the stock first, turns GPU plans on in the
# controller for as long as the test takes, and whatever happens removes the
# GPU node, turns them off again, and checks on Vultr's side that no GPU node
# pool is left. The exit status is 1 if one is.
#
# Needs:    KUBECONFIG, VKE_CLUSTER_ID, VULTR_API_KEY
#           E2E_GPU_MAX_COST   the most it may cost, in dollars, for two
#                              started hours of the plan
# Optional: E2E_GPU_LIMIT      seconds for the scenario (default 3600)
#           E2E_GPU_REMOVE_LIMIT   seconds for the node pool to go after it
#                              (default 900)
set -euo pipefail
: "${KUBECONFIG:?must be set}" "${VKE_CLUSTER_ID:?must be set}" "${VULTR_API_KEY:?must be set}"
: "${E2E_GPU_MAX_COST:?must be set: the most this may cost, in dollars}"
root=$(cd "$(dirname "$0")/../.." && pwd)
plan=vcg-a16-6c-60g-16vram # the one plan in the scenario's NodePool
helm=${HELM:-$(command -v helm || echo "go run helm.sh/helm/v3/cmd/helm@v3.19.0")}
command -v timeout >/dev/null || { echo "timeout (GNU coreutils) is needed; nothing was launched" >&2; exit 2; }

region=$(kubectl get vultrnodeclass e2e -o jsonpath='{.status.region}')
"$root/hack/e2e/survey.py" --region "$region" --plans "$plan" --hours 2 --max-total "$E2E_GPU_MAX_COST"

families() {
  $helm upgrade karpenter "$root/charts/karpenter-provider-vultr" --namespace karpenter --reuse-values \
    --set "vultr.allowedPlanTypes=$1" --wait --timeout 5m
}

finish() {
  status=$?
  trap - EXIT INT TERM
  set +e
  echo "removing the GPU node"
  kubectl -n default delete deployment e2e-gpu e2e-gpu-ordinary --ignore-not-found --timeout=1m
  kubectl delete nodepools.karpenter.sh e2e-gpu e2e-gpu-ordinary --ignore-not-found --wait=false
  # Before the families are turned off, while the controller knows the plan.
  if ! "$root/hack/e2e/pools.py" --nodepool e2e-gpu --expect 0 --wait "${E2E_GPU_REMOVE_LIMIT:-900}"; then
    echo "A GPU NODE POOL IS LEFT, AND BILLS BY THE HOUR. Run hack/e2e/down.sh now." >&2
    status=1
  fi
  families "" || { echo "GPU plans are still turned on in the controller" >&2; status=1; }
  exit "$status"
}
trap finish EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

families 'vc2\,vhf\,vhp\,voc\,vdm'
timeout --foreground --signal=INT --kill-after=60 "${E2E_GPU_LIMIT:-3600}" make -C "$root" e2e E2E_SELECTOR=gpu=true
