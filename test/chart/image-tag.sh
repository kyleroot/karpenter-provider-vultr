#!/usr/bin/env bash
# Checks that the image the chart asks for by default has the tag that the
# image workflow publishes for that version. Needs no cluster. Run it with
# `make chart-lint`.
#
# Optional: HELM   how to run Helm
set -euo pipefail
cd "$(dirname "$0")/../.."
read -ra helm <<<"${HELM:-helm}"
fail() { echo "FAILED: $*" >&2; exit 1; }

version=$(sed -n 's/^appVersion: *"\{0,1\}\([^" ]*\)"\{0,1\} *$/\1/p' charts/karpenter-provider-vultr/Chart.yaml)
[ -n "$version" ] || fail "Chart.yaml has no appVersion"
pattern=$(sed -n 's/^ *type=semver,pattern=//p' .github/workflows/image.yml)
[ "$(grep -c . <<<"$pattern")" -eq 1 ] || fail "expected one semver pattern in image.yml, found: $pattern"
# {{raw}} is the git tag itself, so a release is tagged "v" and the version.
[ "$pattern" = '{{raw}}' ] || fail "the semver pattern in image.yml is $pattern, not {{raw}}"
grep -qxE ' *tags: \["v\*"\]' .github/workflows/image.yml ||
  fail "image.yml does not run for the git tags \"v*\", and only for those"
published=v$version

image=$("${helm[@]}" template karpenter charts/karpenter-provider-vultr --show-only templates/deployment.yaml \
  --set vultr.clusterID=example --set vultr.apiKey.existingSecret=example |
  sed -n 's/^ *image: *"\{0,1\}\([^" ]*\)"\{0,1\} *$/\1/p')
[ "${image##*:}" = "$published" ] || fail "the chart asks for $image, but the workflow publishes the tag $published"
echo "ok: the chart asks for the tag that the workflow publishes, $published"
