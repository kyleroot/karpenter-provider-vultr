#!/usr/bin/env bash
# Runs the NodeOverlay scenarios, test/e2e/overlay-*, on a cluster that
# hack/e2e/up.sh made. THIS SPENDS MONEY: it launches three small nodes.
# See test/e2e/PLAN.md, O29.
#
# The feature gate is off by default, and the rest of the suite is to be run
# as users have it. So this checks both plans' stock and prices, turns the
# gate on for as long as the scenarios take, and whatever happens removes
# their nodes and overlays and turns it off again. Each change of the gate
# restarts the controller: do not run it beside other scenarios. The exit
# status is 1 if a node is left, or the gate is still on.
#
# Needs:    KUBECONFIG, VKE_CLUSTER_ID, VULTR_API_KEY
# Optional: E2E_OVERLAY_LIMIT          seconds for the scenarios (default 3600)
#           E2E_OVERLAY_REMOVE_LIMIT   seconds for the nodes to go after them
#                                      (default 900)
set -euo pipefail
: "${KUBECONFIG:?must be set}" "${VKE_CLUSTER_ID:?must be set}" "${VULTR_API_KEY:?must be set}"
root=$(cd "$(dirname "$0")/../.." && pwd)
plans=vc2-2c-2gb,vhf-2c-2gb # those in the scenarios' NodePools
nodepools=(e2e-overlay-price e2e-overlay-control e2e-overlay-resource)
helm=${HELM:-$(command -v helm || echo "go run helm.sh/helm/v3/cmd/helm@v3.19.0")}
command -v timeout >/dev/null || { echo "timeout (GNU coreutils) is needed; nothing was launched" >&2; exit 2; }

# If the cheaper plan were out of stock, the dearer one would be launched
# without any overlay. And prices differ by region: vhf must be the dearer
# one here, and the cheaper one with the overlay's 50% off.
region=$(kubectl get vultrnodeclass e2e -o jsonpath='{.status.region}')
survey=$("$root/hack/e2e/survey.py" --region "$region" --plans "$plans") || { echo "$survey"; exit 1; }
echo "$survey"
awk -F'[$/]' '/^ *vc2-2c-2gb / { vc2 = $2 + 0 } /^ *vhf-2c-2gb / { vhf = $2 + 0 }
  END { exit !(vc2 > 0 && vhf > vc2 && vhf / 2 < vc2) }' <<<"$survey" ||
  { echo "the prices in $region do not suit the overlay-price scenario; nothing was launched" >&2; exit 1; }

gate() {
  $helm upgrade karpenter "$root/charts/karpenter-provider-vultr" --namespace karpenter --reuse-values \
    --set "settings.featureGates.nodeOverlay=$1" --wait --timeout 5m
}

finish() {
  status=$?
  trap - EXIT INT TERM
  set +e
  echo "removing the nodes and the overlays"
  kubectl -n default delete deployments.apps "${nodepools[@]}" --ignore-not-found --timeout=1m
  kubectl delete nodepools.karpenter.sh "${nodepools[@]}" --ignore-not-found --wait=false
  # One limit for the three together: a node nobody has fails each of them.
  deadline=$((SECONDS + ${E2E_OVERLAY_REMOVE_LIMIT:-900}))
  for nodepool in "${nodepools[@]}"; do
    left=$((deadline - SECONDS))
    if ! "$root/hack/e2e/pools.py" --nodepool "$nodepool" --expect 0 --wait $((left > 0 ? left : 0)); then
      echo "A NODE OF $nodepool IS LEFT, AND BILLS BY THE HOUR. Run hack/e2e/down.sh when the run is over." >&2
      status=1
    fi
  done
  # After the nodes, one of which offers the resource only with its plugin.
  kubectl -n default delete daemonsets.apps e2e-overlay-device-plugin --ignore-not-found --timeout=1m
  kubectl delete nodeoverlays.karpenter.sh e2e-overlay-price e2e-overlay-resource --ignore-not-found --timeout=1m ||
    { echo "a NodeOverlay is left" >&2; status=1; }
  gate false || { echo "the NodeOverlay feature gate is still on in the controller" >&2; status=1; }
  exit "$status"
}
trap finish EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

gate true
timeout --foreground --signal=INT --kill-after=60 "${E2E_OVERLAY_LIMIT:-3600}" make -C "$root" e2e E2E_SELECTOR=overlay=true
