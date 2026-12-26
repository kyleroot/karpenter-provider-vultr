#!/usr/bin/env python3
"""Wait until VKE has an expected number of nodes for a Karpenter NodePool,
optionally in node pools with a given tag. Used by the end-to-end tests to
check Vultr's side, not only the cluster's.

NodePools share VKE's node pools, so which node is whose is read from the
NodeClaims in the cluster. A node that no NodeClaim has may be one that
should have gone, so the count is not right while there is one. With
--wait 0 it looks once, and then such nodes are only named, since another
test may be launching; but with --expect 0 they always count.

With --in-pools N the nodes must also be in exactly N node pools of VKE.

With --pool-key it counts the node pools that have this key instead.

With --list it prints every Karpenter-managed node pool with its nodes
instead, and does not wait.

With --wait-active it waits until every node pool of the cluster, Karpenter's
or not, is active and lists a node. Neither a pool that is not active nor its
cluster can be deleted, so one that is still not active when the wait is over
is named, and the exit status is 1.

Reads VULTR_API_KEY and VKE_CLUSTER_ID from the environment, and the
NodeClaims with kubectl.
"""
import argparse
import http.client
import json
import os
import subprocess
import sys
import time
import urllib.request

MANAGED = "karpenter.ksroot.com/managed"
KEY = "karpenter.ksroot.com/pool-key"
NODEPOOL = "karpenter.sh/nodepool"
# The pool that orphan-pool.py makes has no NodeClaim on purpose.
ORPHAN_KEY = "e2e-orphan"
ERRORS = (OSError, http.client.HTTPException, ValueError, KeyError, subprocess.SubprocessError)


def pools(cluster, key):
    req = urllib.request.Request(
        f"https://api.vultr.com/v2/kubernetes/clusters/{cluster}/node-pools?per_page=500",
        headers={"Authorization": "Bearer " + key, "User-Agent": "karpenter-provider-vultr-e2e"})
    with urllib.request.urlopen(req, timeout=60) as resp:
        return json.load(resp).get("node_pools", [])


def claims():
    """The Karpenter NodePool and the name of the NodeClaim that has each
    instance, by instance id."""
    done = subprocess.run(["kubectl", "--request-timeout=20s", "get", "nodeclaims.karpenter.sh", "-o", "json"],
                          check=True, capture_output=True, text=True, timeout=60)
    out = {}
    for claim in json.loads(done.stdout)["items"]:
        instance = (claim.get("status", {}).get("providerID") or "").removeprefix("vultr://")
        if instance:
            out[instance] = ((claim["metadata"].get("labels") or {}).get(NODEPOOL, "?"), claim["metadata"]["name"])
    return out


def managed(all_pools):
    """The node pools the provider made: "shared" ones, and those of
    earlier versions, which had one for each NodeClaim."""
    return [p for p in all_pools if (p.get("labels") or {}).get(MANAGED) in ("shared", "true")]


def nodes_of(all_pools, owners, nodepool, tag=None):
    """The nodes VKE has for a Karpenter NodePool, and those that no NodeClaim
    has, each as (pool, node). A managed pool that lists no node counts as
    one that nobody has."""
    held, loose = [], []
    for p in managed(all_pools):
        if (p.get("labels") or {}).get(KEY) == ORPHAN_KEY:
            continue
        for node in p.get("nodes") or [{"id": "(no node)"}]:
            owner = owners.get(node.get("id"))
            if owner is None:
                loose.append((p, node))
            elif owner[0] == nodepool and (tag is None or p.get("tag") == tag):
                held.append((p, node))
    return held, loose


def describe(all_pools, owners):
    """One line for each managed node pool and each node of it: what it is,
    who has it and whether VKE will let it be deleted. `owners` is None if
    the NodeClaims are not known."""
    lines = []
    for p in managed(all_pools):
        note = "" if p.get("status") == "active" else "  <- not active: VKE refuses to delete it, or its cluster"
        lines.append(f"{p['id']}  {p.get('status')}  {p.get('plan')}  size={p.get('node_quantity', '?')}  nodes={len(p.get('nodes') or [])}{note}")
        for node in p.get("nodes") or []:
            who = "nodeclaim=(not known)"
            if owners is not None:
                who = "nodepool={} nodeclaim={}".format(*owners[node["id"]]) if node.get("id") in owners else "no nodeclaim"
            lines.append(f"  {node.get('id')}  {node.get('status')}  {who}")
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


def look(cluster, key, args):
    """Whether VKE has what is expected, and a line for each thing found."""
    found = pools(cluster, key)
    if args.pool_key is not None:
        mine = [p for p in managed(found) if (p.get("labels") or {}).get(KEY) == args.pool_key]
        return len(mine) == args.expect, [f"{p['id']} {p.get('label')} {p.get('plan')} {p.get('status')}" for p in mine]
    held, loose = nodes_of(found, claims(), args.nodepool, args.tag)
    right = len(held) == args.expect
    if args.in_pools is not None:
        right = right and len({p["id"] for p, _ in held}) == args.in_pools
    if loose and (args.wait > 0 or args.expect == 0):
        right = False
    line = "node {} of node pool {} ({}, {}, tag={}){}"
    return right, [line.format(n.get("id"), p["id"], p.get("plan"), p.get("status"), p.get("tag"), more)
                   for which, more in ((held, ""), (loose, ": no NodeClaim has it")) for p, n in which]


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--list", action="store_true", help="print every managed node pool and exit")
    parser.add_argument("--wait-active", action="store_true", help="wait until every node pool of the cluster is active and has a node")
    parser.add_argument("--nodepool", help="Karpenter NodePool name")
    parser.add_argument("--pool-key", help="count the VKE node pools with this key instead")
    parser.add_argument("--expect", type=int, help="number expected")
    parser.add_argument("--in-pools", type=int, help="number of VKE node pools the nodes are expected to be in")
    parser.add_argument("--tag", help="only count nodes of node pools with this tag")
    parser.add_argument("--wait", type=int, default=600, help="seconds to wait (default 600)")
    args = parser.parse_args()
    key, cluster = os.environ.get("VULTR_API_KEY", "").strip(), os.environ.get("VKE_CLUSTER_ID", "").strip()
    if not key or not cluster:
        sys.exit("VULTR_API_KEY and VKE_CLUSTER_ID must be set")
    if args.list:
        try:
            owners = claims()
        except ERRORS as err:
            owners = None
            print(f"the NodeClaims could not be listed: {err}", file=sys.stderr)
        for line in describe(pools(cluster, key), owners):
            print(line)
        return 0
    if args.wait_active:
        return wait_active(cluster, key, args.wait)
    if (args.nodepool is None) == (args.pool_key is None) or args.expect is None:
        parser.error("--expect and either --nodepool or --pool-key are required unless --list or --wait-active is given")

    what = f"{args.expect} node(s) for {args.nodepool}" if args.pool_key is None else f"{args.expect} node pool(s) with the key {args.pool_key}"
    if args.in_pools is not None:
        what += f" in {args.in_pools} node pool(s)"
    deadline = time.time() + args.wait
    while True:
        try:
            right, lines = look(cluster, key, args)
        except ERRORS as err:
            right, lines = False, [f"could not look: {err}"]
        if right or time.time() > deadline or args.wait == 0:
            break
        time.sleep(15)
    print(f"{what}, as expected" if right else f"expected {what}; found:", file=sys.stdout if right else sys.stderr)
    for line in lines:
        print(f"  {line}", file=sys.stdout if right else sys.stderr)
    return 0 if right else 1


if __name__ == "__main__":
    sys.exit(main())
