#!/usr/bin/env bash
# Installs the Helm chart on a throwaway local cluster (kind), beside a fake
# Vultr API, and checks that the controller starts, stays up and does its
# regular work. It needs no Vultr account and costs nothing. No node is ever
# launched, so it says nothing about VKE. See docs/development.md.
#
# Run it with `make chart-test`, after `make chart-test-images`.
#
# Needs:    docker, kubectl, openssl
# Optional: KIND, HELM       how to run them
#           STAY_UP          seconds the controller is watched (default 100:
#                            garbage collection runs once a minute)
#           KEEP_CLUSTER=1   leave the cluster for a look around
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
here=$root/test/chart
read -ra kind <<<"${KIND:-kind}"
read -ra helm <<<"${HELM:-helm}"
stay_up=${STAY_UP:-100}
cluster=karpenter-chart-test
# v1.36 is the minor last tested on VKE. The image and its digest are from the
# release notes of the kind version in the Makefile; change them together.
node_image=kindest/node:v1.36.4@sha256:099e049362a1526b2db71494e1947aae99bd16290d7c895f2b7ea312e3cbfaed
work=$(mktemp -d)
# A kubeconfig of its own: this never touches another cluster.
export KUBECONFIG=$work/kubeconfig

step() { printf '\n=== %s\n' "$*"; }
ok() { echo "ok: $*"; }
fail() { echo "FAILED: $*" >&2; exit 1; }
# For requests that answer at once; those that wait have a --timeout.
k() { kubectl --request-timeout=30s "$@"; }

finish() {
  status=$?
  trap - EXIT
  set +e
  if [ "$status" -ne 0 ] && [ -s "$KUBECONFIG" ]; then
    step "what the cluster looked like"
    k get pods,deployments,leases -A -o wide
    k get nodepools,vultrnodeclasses,nodeclaims -o yaml
    k describe pods -n karpenter
    k describe pods -n fake-vultr
    k get events -A --sort-by=.lastTimestamp
    step "the controller's log"
    k logs -n karpenter -l app.kubernetes.io/name=karpenter --tail=300 --prefix
    k logs -n karpenter -l app.kubernetes.io/name=karpenter --tail=100 --prefix --previous
    step "the fake Vultr API's log"
    k logs -n fake-vultr deploy/fake-vultr --tail=200
  fi
  if [ -n "${KEEP_CLUSTER:-}" ]; then
    echo "kept: export KUBECONFIG=$KUBECONFIG"
  else
    "${kind[@]}" delete cluster --name "$cluster"
    rm -rf "$work"
  fi
  exit "$status"
}
trap finish EXIT

# eventually SECONDS WHAT COMMAND...: tries COMMAND until it succeeds.
eventually() {
  local deadline=$((SECONDS + $1)) what=$2
  shift 2
  until "$@"; do
    [ "$SECONDS" -lt "$deadline" ] || fail "$what"
    sleep 3
  done
  ok "$what"
}

step "a cluster"
"${kind[@]}" create cluster --name "$cluster" --image "$node_image" --config "$here/kind.yaml" --wait 3m
"${kind[@]}" load docker-image --name "$cluster" karpenter-provider-vultr:ci fake-vultr:ci
kubectl wait --for=condition=Ready pods --all -A --timeout=3m

step "the fake Vultr API"
key=dummy-$(openssl rand -hex 16)
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days 1 -subj /CN=fake-vultr \
  -addext "subjectAltName=DNS:fake-vultr.fake-vultr.svc" -keyout "$work/tls.key" -out "$work/tls.crt" 2>/dev/null
k create namespace fake-vultr
k -n fake-vultr create secret tls tls --cert="$work/tls.crt" --key="$work/tls.key"
k -n fake-vultr create secret generic accepted-key --from-literal=api-key="$key"
k apply -f "$here/fake-vultr.yaml"
kubectl -n fake-vultr rollout status deploy/fake-vultr --timeout=2m

step "the chart, installed as docs/installation.md says"
k create namespace karpenter
k -n karpenter create secret generic vultr-api-key --from-literal=api-key="$key"
k -n karpenter create configmap fake-vultr-ca --from-file=ca.crt="$work/tls.crt"
"${helm[@]}" install karpenter "$root/charts/karpenter-provider-vultr" \
  --namespace karpenter \
  --set vultr.clusterID=cluster-1 \
  --set vultr.apiKey.existingSecret=vultr-api-key \
  -f "$here/values.yaml"

step "it starts"
crds=0
for f in "$root"/charts/karpenter-provider-vultr/crds/*.yaml; do
  kubectl wait --for=condition=Established --timeout=1m -f "$f"
  crds=$((crds + 1))
done
[ "$crds" -gt 0 ] || fail "the chart has no CRDs"
ok "all $crds CRDs are established"
kubectl -n karpenter rollout status deploy/karpenter --timeout=3m
pods() { k -n karpenter get pods -l app.kubernetes.io/name=karpenter "$@"; }
read -ra names <<<"$(pods -o jsonpath='{.items[*].metadata.name}')"
[ "${#names[@]}" -eq 2 ] || fail "expected two pods, found ${#names[@]}"
[ "$(pods -o jsonpath='{range .items[*]}{.spec.nodeName}{"\n"}{end}' | sort -u | grep -c .)" -eq 2 ] || fail "the two replicas share a node"
ok "two replicas are ready, on different nodes"
started=$(pods -o jsonpath='{range .items[*]}{.metadata.uid}{"\n"}{end}' | sort)

leader=""
led() {
  local holder name
  holder=$(k -n karpenter get lease karpenter-leader-election -o jsonpath='{.spec.holderIdentity}' 2>/dev/null) || return 1
  for name in "${names[@]}"; do
    case "$holder" in "$name"_*) leader=$name; return 0 ;; esac
  done
  return 1
}
eventually 60 "one of the pods holds the leader lease" led
echo "leader: $leader"

for name in "${names[@]}"; do
  for path in healthz readyz; do
    [ "$(k get --raw "/api/v1/namespaces/karpenter/pods/$name:8081/proxy/$path")" = ok ] || fail "/$path of $name does not answer ok"
  done
done
ok "/healthz and /readyz answer on both pods"

step "a VultrNodeClass and a NodePool"
k apply -f "$root/examples/default.yaml"
kubectl wait --for=condition=Ready vultrnodeclass/default --timeout=2m
region=$(k get vultrnodeclass default -o jsonpath='{.status.region}')
[ "$region" = ewr ] || fail "the VultrNodeClass has region '$region', not the fake cluster's"
ok "the VultrNodeClass is Ready, with the fake cluster's region"
kubectl wait --for=condition=Ready nodepool/default --timeout=2m
ok "the NodePool is Ready"

# Events have RBAC rules of their own. This NodePool accepts spot capacity
# only, about which the provider warns: Vultr has none.
k apply -f - <<'YAML'
apiVersion: karpenter.sh/v1
kind: NodePool
metadata:
  name: warned
spec:
  template:
    spec:
      nodeClassRef:
        group: karpenter.ksroot.com
        kind: VultrNodeClass
        name: default
      requirements:
        - key: karpenter.sh/capacity-type
          operator: In
          values: ["spot"]
        - key: karpenter.ksroot.com/instance-family
          operator: In
          values: ["vc2"]
YAML
warned() { [ -n "$(k get events -A --field-selector reason=OnDemandNotAllowed,involvedObject.name=warned -o name)" ]; }
eventually 60 "the controller can record an event" warned

# The overlay controller runs only with its feature gate, which values.yaml
# turns on. It writes the status of each NodeOverlay.
k apply -f - <<'YAML'
apiVersion: karpenter.sh/v1alpha1
kind: NodeOverlay
metadata:
  name: discount
spec:
  requirements:
    - key: karpenter.ksroot.com/instance-family
      operator: In
      values: ["vhp"]
  priceAdjustment: "-20%"
YAML
kubectl wait --for=condition=Ready nodeoverlay/discount --timeout=1m
ok "a NodeOverlay is evaluated and becomes Ready"

step "it stays up for $stay_up seconds"
sleep "$stay_up"
[ "$(pods -o jsonpath='{range .items[*]}{.metadata.uid}{"\n"}{end}' | sort)" = "$started" ] || fail "the pods are not those that started"
restarts=$(pods -o jsonpath='{range .items[*]}{.status.containerStatuses[0].restartCount}{"\n"}{end}' | paste -sd' ')
[ "$restarts" = "0 0" ] || fail "restarts: $restarts"
kubectl -n karpenter rollout status deploy/karpenter --timeout=10s
ok "the same two pods are ready, with no restart"
led || fail "the leader lease is no longer held"
ok "$leader holds the leader lease"

step "its metrics"
k get --raw "/api/v1/namespaces/karpenter/pods/$leader:8080/proxy/metrics" >"$work/metrics"
# To a file, not into `grep -q`: that closes the pipe at the first match, and
# with pipefail a kubectl that is still writing then counts as a failure.
k get --raw "/api/v1/namespaces/karpenter/services/karpenter:http-metrics/proxy/metrics" >"$work/service-metrics"
grep -q '^karpenter_' "$work/service-metrics" || fail "no metrics through the Service"
grep '^karpenter_vultr_api_requests_total' "$work/metrics" || fail "no request to the API was counted"
grep -Eq '^karpenter_vultr_catalogue_plans [1-9]' "$work/metrics" || fail "no plan is offered"
ok "metrics answer on the leader and through the Service, and plans are offered"

step "what it asked of the API"
k -n fake-vultr logs deploy/fake-vultr >"$work/api.log"
sed -E 's/^[^ ]+ [^ ]+ //' "$work/api.log" | sort | uniq -c
for path in /v2/plans /v2/regions/ewr/availability /v2/kubernetes/clusters/cluster-1 /v2/kubernetes/clusters/cluster-1/node-pools; do
  grep -qF "GET \"$path\" 200" "$work/api.log" || fail "GET $path was never answered with 200"
done
ok "the plans, the stock, the cluster and the node pools were read, with the key from the Secret"
! grep -E 'UNKNOWN| [45][0-9][0-9]$' "$work/api.log" || fail "the fake refused a request"
! grep -E '(POST|DELETE) ' "$work/api.log" || fail "a node pool was created or deleted"
[ -z "$(k get nodeclaims -o name)" ] || fail "there are NodeClaims, though no pod needs a node"
ok "no request was refused, and no node was launched"

step "its log"
for name in "${names[@]}"; do k -n karpenter logs "$name"; done >"$work/controller.log"
[ -s "$work/controller.log" ] || fail "the log is empty"
grep -q "discovered VKE cluster" "$work/controller.log" || fail "the line docs/installation.md looks for is not in the log"
! grep -i forbidden "$work/controller.log" || fail "the chart's RBAC rules lack something"
! grep -F "$key" "$work/controller.log" || fail "the API key is in the log"
# When both replicas start at the same moment, both try to create the lease.
# One is refused, logs that as an error, and waits as the standby. That line,
# once, is an ordinary first election; any other error is a failure.
race='"message":"Error initially creating lease lock","lock":"karpenter/karpenter-leader-election","error":"leases.coordination.k8s.io \"karpenter-leader-election\" already exists"}'
raced=$(grep -cF "$race" "$work/controller.log" || true)
[ "$raced" -le 1 ] || fail "the lease was found to exist already $raced times, with two replicas"
! grep '"level":"ERROR"' "$work/controller.log" | grep -vF "$race" || fail "the controller logged an error"
ok "$(wc -l <"$work/controller.log") lines, without \"forbidden\", the API key or an error (replicas that met while creating the lease: $raced)"

step "removing everything, as docs/installation.md says"
kubectl delete nodeoverlay discount --timeout=1m
kubectl delete nodepools.karpenter.sh --all --timeout=1m
kubectl delete vultrnodeclass default --timeout=1m
ok "the NodePools and the VultrNodeClass go, so the finalizers are lifted"
"${helm[@]}" uninstall karpenter --namespace karpenter --wait --timeout 2m
ok "the chart uninstalls"

step "every check passed in $SECONDS seconds"
