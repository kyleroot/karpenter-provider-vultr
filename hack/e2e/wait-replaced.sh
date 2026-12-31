#!/usr/bin/env bash
# Usage: wait-replaced.sh NODEPOOL OLD_NODECLAIM
# Waits until the NodePool has exactly one NodeClaim, it is Ready, and it is
# not OLD_NODECLAIM: that is, until Karpenter has replaced the node. Gives up
# after 20 minutes, for the reason given in .chainsaw.yaml.
set -euo pipefail
nodepool=$1 old=$2
for _ in $(seq 1 120); do
  current=$(kubectl get nodeclaims.karpenter.sh -l "karpenter.sh/nodepool=$nodepool" \
    -o jsonpath='{range .items[*]}{.metadata.name}={.status.conditions[?(@.type=="Ready")].status}{"\n"}{end}')
  if [ "$(printf '%s\n' "$current" | grep -c .)" = 1 ] && [ "${current%%=*}" != "$old" ] && [ "${current##*=}" = True ]; then
    echo "replaced $old with ${current%%=*}"
    exit 0
  fi
  sleep 10
done
echo "node was not replaced; NodeClaims now:" >&2
printf '%s\n' "$current" >&2
exit 1
