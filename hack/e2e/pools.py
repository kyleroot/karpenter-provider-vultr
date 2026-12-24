#!/usr/bin/env python3
"""Wait until the VKE cluster holds an expected number of Karpenter-managed
node pools for a NodePool, optionally with a given tag. Used by the
end-to-end tests to check Vultr's side, not only the cluster's.

With --list it prints every Karpenter-managed node pool and its status
instead, and does not wait.

With --wait-active it waits until every node pool of the cluster, Karpenter's
or not, is active and lists a node. Neither a pool that is not active nor its
cluster can be deleted, so one that is still not active when the wait is over
is named, and the exit status is 1.

Reads VULTR_API_KEY and VKE_CLUSTER_ID from the environment.
"""
import argparse
import http.client
import json
import os
import sys
import time
import urllib.request

MANAGED = "karpenter.ksroot.com/managed"
NODEPOOL = "karpenter.ksroot.com/nodepool"
NODECLAIM = "karpenter.ksroot.com/nodeclaim"


def pools(cluster, key):
    req = urllib.request.Request(
        f"https://api.vultr.com/v2/kubernetes/clusters/{cluster}/node-pools?per_page=500",
        headers={"Authorization": "Bearer " + key, "User-Agent": "karpenter-provider-vultr-e2e"})
    with urllib.request.urlopen(req, timeout=60) as resp:
        return json.load(resp).get("node_pools", [])


def describe(all_pools):
    """One line for each managed node pool: what it is and whether VKE will
    let it be deleted."""
    lines = []
    for p in all_pools:
        labels = p.get("labels") or {}
        if labels.get(MANAGED) != "true":
            continue
        note = "" if p.get("status") == "active" else "  <- not active: VKE refuses to delete it, or its cluster"
        lines.append(f"{p['id']}  {p.get('status')}  {p.get('plan')}  nodes={len(p.get('nodes') or [])}"
                     f"  nodeclaim={labels.get(NODECLAIM, '?')}  nodepool={labels.get(NODEPOOL, '?')}{note}")
    return lines or ["no Karpenter-managed node pools"]


def not_ready(all_pools):
    """One line for each node pool that is not active or lists no node."""
    return [f"node pool {p.get('id')} ({p.get('label')}, {p.get('plan')}): {p.get('status')}, {len(p.get('nodes') or [])} node(s)"
            for p in all_pools if p.get("status") != "active" or not p.get("nodes")]


def wait_active(cluster, key, wait):
    deadline = time.time() + wait
    while True:
        try:
            found = pools(cluster, key)
            waiting = not_ready(found) if found else ["the cluster lists no node pool"]
        except (OSError, http.client.HTTPException, ValueError) as err:
            waiting = [f"the node pools could not be listed: {err}"]
        if not waiting:
            print(f"all {len(found)} node pool(s) are active")
            return 0
        if time.time() > deadline:
            print(f"NOT ACTIVE after {wait} seconds:", file=sys.stderr)
            for line in waiting:
                print(f"  {line}", file=sys.stderr)
            return 1
        time.sleep(15)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--list", action="store_true", help="print every managed node pool and exit")
    parser.add_argument("--wait-active", action="store_true", help="wait until every node pool of the cluster is active and has a node")
    parser.add_argument("--nodepool", help="Karpenter NodePool name")
    parser.add_argument("--expect", type=int, help="number of managed node pools expected")
    parser.add_argument("--tag", help="only count node pools with this tag")
    parser.add_argument("--wait", type=int, default=600, help="seconds to wait (default 600)")
    args = parser.parse_args()
    key, cluster = os.environ.get("VULTR_API_KEY", "").strip(), os.environ.get("VKE_CLUSTER_ID", "").strip()
    if not key or not cluster:
        sys.exit("VULTR_API_KEY and VKE_CLUSTER_ID must be set")
    if args.list:
        for line in describe(pools(cluster, key)):
            print(line)
        return 0
    if args.wait_active:
        return wait_active(cluster, key, args.wait)
    if args.nodepool is None or args.expect is None:
        parser.error("--nodepool and --expect are required unless --list or --wait-active is given")

    deadline = time.time() + args.wait
    while True:
        mine = [p for p in pools(cluster, key)
                if (p.get("labels") or {}).get(MANAGED) == "true"
                and (p.get("labels") or {}).get(NODEPOOL) == args.nodepool
                and (args.tag is None or p.get("tag") == args.tag)]
        if len(mine) == args.expect:
            print(f"{len(mine)} managed node pool(s) for {args.nodepool}, as expected")
            return 0
        if time.time() > deadline:
            print(f"expected {args.expect} managed node pool(s) for {args.nodepool}, found {len(mine)}:", file=sys.stderr)
            for p in mine:
                print(f"  {p['id']} {p.get('label')} {p.get('plan')} {p.get('status')} tag={p.get('tag')}", file=sys.stderr)
            return 1
        time.sleep(15)


if __name__ == "__main__":
    sys.exit(main())
