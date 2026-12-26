#!/usr/bin/env bash
# Renders the chart and checks FEATURE_GATES: every gate is off by default,
# and each value turns on its own gate and leaves the others as they were.
# Needs no cluster. Run it with `make chart-lint`.
#
# Optional: HELM   how to run Helm
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
read -ra helm <<<"${HELM:-helm}"

# value under settings.featureGates : Karpenter's name for the gate
gates=(
  staticCapacity:StaticCapacity
  spotToSpotConsolidation:SpotToSpotConsolidation
  nodeRepair:NodeRepair
  capacityBuffer:CapacityBuffer
  podDeletionCostManagement:PodDeletionCostManagement
  nodeOverlay:NodeOverlay
)

rendered() {
  "${helm[@]}" template karpenter "$root/charts/karpenter-provider-vultr" --show-only templates/deployment.yaml \
    --set vultr.clusterID=example --set vultr.apiKey.existingSecret=example "$@" |
    sed -n '/name: FEATURE_GATES$/{n;s/^ *value: "\(.*\)"$/\1/p;}'
}

# expected VALUE: the gates, with the one that VALUE sets turned on.
expected() {
  local gate out=()
  for gate in "${gates[@]}"; do
    if [ "${gate%%:*}" = "$1" ]; then out+=("${gate##*:}=true"); else out+=("${gate##*:}=false"); fi
  done
  (IFS=,; echo "${out[*]}")
}

check() {
  local what=$1 want=$2 got
  shift 2
  got=$(rendered "$@")
  [ "$got" = "$want" ] || { printf 'FAILED: FEATURE_GATES %s\n  got:  %s\n  want: %s\n' "$what" "$got" "$want" >&2; exit 1; }
  echo "ok: FEATURE_GATES $what"
}

check "by default" "$(expected none)"
for gate in "${gates[@]}"; do
  value=${gate%%:*}
  check "with $value" "$(expected "$value")" --set "settings.featureGates.$value=true"
done
