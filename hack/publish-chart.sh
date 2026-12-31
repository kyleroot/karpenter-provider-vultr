#!/usr/bin/env bash
# Publishes the Helm chart as an OCI artifact, for the `image` workflow. Run
# by hand it does the same with whatever login Helm or Docker has.
#
#   publish-chart.sh check v0.1.0     is this the git tag of the chart's version?
#   publish-chart.sh publish v0.1.0   the same, then package and push the chart
#
# Optional: HELM             how to run Helm
#           CHART_REGISTRY   where the chart goes (default
#                            oci://ghcr.io/kyleroot/charts)
set -euo pipefail
cd "$(dirname "$0")/.."
chart=charts/karpenter-provider-vultr
usage() { echo "usage: $0 check|publish v<version>" >&2; exit 2; }
[ "$#" -eq 2 ] || usage
case "$1" in check|publish) ;; *) usage ;; esac
tag=$2

# No build metadata ("+..."): a container tag cannot hold it.
number='(0|[1-9][0-9]*)'
word="($number|[0-9]*[A-Za-z-][0-9A-Za-z-]*)"
[[ $tag =~ ^v$number\.$number\.$number(-$word(\.$word)*)?$ ]] ||
  { echo "$tag is not a release tag such as v0.1.0 or v0.2.0-rc.1; nothing was published" >&2; exit 1; }
# The chart asks for the image named after appVersion, so both must be the tag.
for field in version appVersion; do
  value=$(sed -n "s/^$field: *\"\{0,1\}\([^\" ]*\)\"\{0,1\} *\$/\1/p" "$chart/Chart.yaml")
  [ "v$value" = "$tag" ] ||
    { echo "the tag is $tag, but $field in $chart/Chart.yaml is '$value'; nothing was published" >&2; exit 1; }
done
echo "ok: the chart's version and appVersion are those of $tag"
[ "$1" = publish ] || exit 0

read -ra helm <<<"${HELM:-helm}"
out=$(mktemp -d)
trap 'rm -rf "$out"' EXIT
"${helm[@]}" package "$chart" --destination "$out"
"${helm[@]}" push "$out/karpenter-provider-vultr-${tag#v}.tgz" "${CHART_REGISTRY:-oci://ghcr.io/kyleroot/charts}"
