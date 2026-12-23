#!/usr/bin/env python3
"""Create, or delete, a VKE node pool that carries Karpenter's labels but
belongs to no NodeClaim: what a controller leaves behind if it stops right
after creating a pool. Used by the end-to-end test of garbage collection.

  orphan-pool.py create    make the pool; garbage collection should remove it
  orphan-pool.py delete    remove whatever the test left (for cleanup)

Reads VULTR_API_KEY and VKE_CLUSTER_ID from the environment. `delete` only
touches pools whose Karpenter NodePool label is the test's own.
"""
import json
import os
import sys
import urllib.error
import urllib.request

NODEPOOL = "e2e-orphan"
GROUP = "karpenter.ksroot.com"


def body(uid):
    """The node pool to create. One small node, tainted so that nothing is
    scheduled onto it, labelled as the provider labels its own pools."""
    return {
        "label": NODEPOOL,
        "plan": "vc2-1c-2gb",
        "node_quantity": 1,
        "min_nodes": 1,
        "max_nodes": 1,
        "auto_scaler": False,
        "tag": "karpenter-e2e",
        "labels": {
            f"{GROUP}/managed": "true",
            f"{GROUP}/nodeclaim": NODEPOOL,
            f"{GROUP}/nodeclaim-uid": uid,
            f"{GROUP}/nodepool": NODEPOOL,
            f"{GROUP}/pool-strategy": "per-claim",
        },
        "taints": [{"key": "e2e.karpenter.ksroot.com/test", "value": "true", "effect": "NoSchedule"}],
    }


def mine(pools):
    """The ids of the pools this test made, among a cluster's pools."""
    return [p["id"] for p in pools
            if (p.get("labels") or {}).get(f"{GROUP}/managed") == "true"
            and (p.get("labels") or {}).get(f"{GROUP}/nodepool") == NODEPOOL]


def call(method, path, key, payload=None):
    req = urllib.request.Request("https://api.vultr.com/v2" + path, method=method,
                                 data=json.dumps(payload).encode() if payload is not None else None,
                                 headers={"Authorization": "Bearer " + key, "Content-Type": "application/json",
                                          "User-Agent": "karpenter-provider-vultr-e2e"})
    try:
        with urllib.request.urlopen(req, timeout=60) as resp:
            text = resp.read()
            return resp.status, (json.loads(text) if text else {})
    except urllib.error.HTTPError as err:
        return err.code, {"error": err.read().decode(errors="replace")[:300]}


def main():
    if len(sys.argv) != 2 or sys.argv[1] not in ("create", "delete"):
        print(__doc__)
        return 2
    key, cluster = os.environ.get("VULTR_API_KEY", "").strip(), os.environ.get("VKE_CLUSTER_ID", "").strip()
    if not key or not cluster:
        sys.exit("VULTR_API_KEY and VKE_CLUSTER_ID must be set")
    base = f"/kubernetes/clusters/{cluster}/node-pools"

    if sys.argv[1] == "create":
        status, out = call("POST", base, key, body("e2e-orphan-" + os.urandom(4).hex()))
        if status not in (200, 201):
            sys.exit(f"creating the pool: HTTP {status}: {out.get('error')}")
        print(f"created node pool {out.get('node_pool', {}).get('id')} with Karpenter's labels and no NodeClaim")
        return 0

    status, out = call("GET", base + "?per_page=500", key)
    if status != 200:
        sys.exit(f"listing node pools: HTTP {status}: {out.get('error')}")
    left = 0
    for pool_id in mine(out.get("node_pools", [])):
        status, out = call("DELETE", f"{base}/{pool_id}", key)
        if status in (200, 204, 404):
            print(f"deleted node pool {pool_id}")
        else:
            left += 1
            print(f"node pool {pool_id} could not be deleted: HTTP {status}: {out.get('error')}", file=sys.stderr)
    return 1 if left else 0


if __name__ == "__main__":
    sys.exit(main())
