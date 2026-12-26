#!/usr/bin/env python3
"""Alter a Karpenter-managed VKE node pool out of band so drift tests can
verify Karpenter detects NodePoolAltered and replaces it.

NodePools share VKE's node pools, so the pool is found through the NodeClaims,
and one that holds a node of another NodePool is not touched.

Reads VULTR_API_KEY and VKE_CLUSTER_ID from the environment, and the
NodeClaims with kubectl.
"""
import argparse
import json
import os
import sys
import urllib.request

import pools as vke

API = "https://api.vultr.com/v2"


def call(method, path, key, payload=None):
    data = json.dumps(payload).encode() if payload is not None else None
    headers = {
        "Authorization": "Bearer " + key,
        "User-Agent": "karpenter-provider-vultr-e2e",
    }
    if data is not None:
        headers["Content-Type"] = "application/json"
    req = urllib.request.Request(API + path, method=method, headers=headers, data=data)
    with urllib.request.urlopen(req, timeout=60) as resp:
        body = resp.read()
        return json.loads(body) if body else {}


def pick(all_pools, owners, nodepool):
    """The one managed pool that holds the NodePool's nodes and no others."""
    held, _ = vke.nodes_of(all_pools, owners, nodepool)
    found = {p["id"]: p for p, _ in held}
    if len(found) != 1:
        sys.exit(f"expected 1 managed node pool for {nodepool}, found {len(found)}")
    pool = next(iter(found.values()))
    others = [n["id"] for n in pool["nodes"] if owners.get(n["id"], ("",))[0] != nodepool]
    if others:
        sys.exit(f"node pool {pool['id']} also holds {', '.join(others)}, which {nodepool} does not have; it was not altered")
    return pool


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--nodepool", required=True, help="Karpenter NodePool name")
    parser.add_argument("--auto-scaler", action="store_true", help="enable the VKE autoscaler on the pool")
    args = parser.parse_args()
    key = os.environ.get("VULTR_API_KEY", "").strip()
    cluster = os.environ.get("VKE_CLUSTER_ID", "").strip()
    if not key or not cluster:
        sys.exit("VULTR_API_KEY and VKE_CLUSTER_ID must be set")

    pool = pick(vke.pools(cluster, key), vke.claims(), args.nodepool)
    patch = {}
    if args.auto_scaler:
        patch = {"auto_scaler": True, "min_nodes": 1, "max_nodes": 2}
    if not patch:
        sys.exit("nothing to alter")

    call("PATCH", f"/kubernetes/clusters/{cluster}/node-pools/{pool['id']}", key, patch)
    print(f"altered node pool {pool['id']} for {args.nodepool}: {patch}")


if __name__ == "__main__":
    main()
