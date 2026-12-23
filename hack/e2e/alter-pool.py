#!/usr/bin/env python3
"""Alter a Karpenter-managed VKE node pool out of band so drift tests can
verify Karpenter detects NodePoolAltered and replaces it.

Reads VULTR_API_KEY and VKE_CLUSTER_ID from the environment.
"""
import argparse
import json
import os
import sys
import urllib.request

MANAGED = "karpenter.ksroot.com/managed"
NODEPOOL = "karpenter.ksroot.com/nodepool"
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


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--nodepool", required=True, help="Karpenter NodePool name")
    parser.add_argument("--auto-scaler", action="store_true", help="enable the VKE autoscaler on the pool")
    args = parser.parse_args()
    key = os.environ.get("VULTR_API_KEY", "").strip()
    cluster = os.environ.get("VKE_CLUSTER_ID", "").strip()
    if not key or not cluster:
        sys.exit("VULTR_API_KEY and VKE_CLUSTER_ID must be set")

    pools = call("GET", f"/kubernetes/clusters/{cluster}/node-pools?per_page=500", key).get("node_pools", [])
    mine = [
        p for p in pools
        if (p.get("labels") or {}).get(MANAGED) == "true"
        and (p.get("labels") or {}).get(NODEPOOL) == args.nodepool
    ]
    if len(mine) != 1:
        sys.exit(f"expected 1 managed node pool for {args.nodepool}, found {len(mine)}")

    pool = mine[0]
    patch = {}
    if args.auto_scaler:
        patch = {"auto_scaler": True, "min_nodes": 1, "max_nodes": 2}
    if not patch:
        sys.exit("nothing to alter")

    call("PATCH", f"/kubernetes/clusters/{cluster}/node-pools/{pool['id']}", key, patch)
    print(f"altered node pool {pool['id']} for {args.nodepool}: {patch}")


if __name__ == "__main__":
    main()
