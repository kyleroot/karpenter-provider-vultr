#!/usr/bin/env bash
# Checks that the packaged chart carries LICENSE and NOTICE, and that NOTICE
# holds the notice of the pinned Karpenter release, from which the chart is
# adapted. Needs no cluster. Run it with `make chart-lint`.
#
# Optional: HELM   how to run Helm
set -euo pipefail
cd "$(dirname "$0")/../.."
read -ra helm <<<"${HELM:-helm}"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

upstream=$(cat "$(go list -m -f '{{.Dir}}' sigs.k8s.io/karpenter)/NOTICE")
[[ -n $upstream && $(<NOTICE) == *"$upstream"* ]] ||
  { echo "FAILED: NOTICE does not hold the notice of the pinned Karpenter release" >&2; exit 1; }
echo "ok: NOTICE holds Karpenter's notice"

"${helm[@]}" package charts/karpenter-provider-vultr --destination "$work" >/dev/null
tar -xzf "$work"/*.tgz -C "$work"
for file in LICENSE NOTICE; do
  cmp "$file" "$work/karpenter-provider-vultr/$file" || { echo "FAILED: the packaged chart lacks the current $file" >&2; exit 1; }
  echo "ok: the packaged chart carries $file"
done
