#!/usr/bin/env bash
# Makes a cluster, launches one plan of each family and size on it to compare
# the nodes with the provider's predictions, and destroys the cluster,
# whatever happens. THIS SPENDS MONEY. See run B in test/e2e/PLAN.md.
#
# It has a state directory and a cluster name of its own, so that it never
# touches the cluster of the end-to-end suite. Run again after a failure, it
# goes on with the plans that have no result.
#
# Needs:    VULTR_API_KEY, and what up.sh needs
#           E2E_SURVEY_MAX_COST     the most the surveyed nodes may cost
#                                   together, in dollars
# Optional: E2E_SURVEY_MAX_HOURLY   leave out plans above this price
#                                   (default 1)
#           E2E_REGION              default waw, which had every plan on
#                                   2026-12-25
#           E2E_SURVEY_DRY_RUN=1    print the plans and the cost, and stop
set -euo pipefail
: "${E2E_SURVEY_MAX_COST:?must be set: the most the nodes may cost together, in dollars}"
root=$(cd "$(dirname "$0")/../.." && pwd)
state=${E2E_STATE_DIR:-$HOME/.local/state/karpenter-e2e}/survey
export E2E_STATE_DIR=$state E2E_LABEL=karpenter-survey E2E_REGION=${E2E_REGION:-waw} KUBECONFIG=$state/kubeconfig
results=$state/results.jsonl
max_hourly=${E2E_SURVEY_MAX_HOURLY:-1}

"$root/hack/e2e/survey.py" --region "$E2E_REGION" --per-size --max-hourly "$max_hourly" --max-total "$E2E_SURVEY_MAX_COST"
[ -z "${E2E_SURVEY_DRY_RUN:-}" ] || exit 0
: "${VULTR_API_KEY:?must be set}"
mkdir -p "$state" && chmod 700 "$state"
if [ -s "$state/terraform.tfstate" ] && [ -n "$(terraform -chdir="$root/hack/test-cluster" state list -state="$state/terraform.tfstate")" ]; then
  echo "$state holds a cluster from an earlier run. Remove it first: E2E_STATE_DIR=$state E2E_LABEL=$E2E_LABEL hack/e2e/down.sh" >&2
  exit 1
fi

child=""
finish() {
  status=$?
  trap '' INT TERM # nothing may stop the teardown
  trap - EXIT
  echo "tearing down"
  "$root/hack/e2e/down.sh" || { echo "TEARDOWN FAILED: read what it says is left" >&2; status=1; }
  exit "$status"
}
# A signal goes on to the step that is running, which has to end by itself:
# the survey removes its nodes first.
interrupted() {
  if [ -n "$child" ]; then
    kill -TERM "$child" 2>/dev/null || true
    while kill -0 "$child" 2>/dev/null; do wait "$child" || true; done
  fi
  exit 130
}
step() {
  "$@" &
  child=$!
  wait "$child"
  child=""
}
trap finish EXIT
trap interrupted INT TERM

step "$root/hack/e2e/up.sh"
VKE_CLUSTER_ID=$(terraform -chdir="$root/hack/test-cluster" output -state="$state/terraform.tfstate" -raw cluster_id)
export VKE_CLUSTER_ID
step "$root/hack/e2e/survey-run.py" run --per-size --max-hourly "$max_hourly" --max-total "$E2E_SURVEY_MAX_COST" "$results"
