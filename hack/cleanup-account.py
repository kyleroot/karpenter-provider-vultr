#!/usr/bin/env python3
"""Find, and optionally delete, what tests left behind in a Vultr account.

By default this only LISTS. Nothing is deleted without --delete.

Two scopes:

  default       VKE clusters whose label starts with --prefix (default
                "karpenter-test"), deleted together with the node pools,
                load balancers and block storage linked to them.

  --everything  Additionally every instance, load balancer, block storage
                volume and VPC in the account. For an account used ONLY for
                testing. It refuses to run unless VULTR_TEST_ACCOUNT_EMAIL is
                set and equals the email of the account the key belongs to,
                so that it cannot empty the wrong account by mistake.

The API key is read from the VULTR_API_KEY environment variable.

A cluster that holds a node pool which is not yet active cannot be deleted
(VKE answers 409). With --delete, the node pools of such a cluster that are
active are deleted one by one, so that their nodes stop billing, and the
pools in the way are named. One that never becomes active is for Vultr
support to remove.

Exit status: 0 if nothing is left in scope, 1 if something is (which is
always the case for a listing that finds something), 2 on a usage error.
"""
import argparse
import json
import os
import sys
import time
import urllib.error
import urllib.request

API = "https://api.vultr.com/v2"


class Vultr:
    def __init__(self, key):
        self.key = key

    def call(self, method, path):
        req = urllib.request.Request(API + path, method=method, headers={
            "Authorization": "Bearer " + self.key,
            "User-Agent": "karpenter-provider-vultr-cleanup",
        })
        for attempt in range(5):
            try:
                with urllib.request.urlopen(req, timeout=90) as resp:
                    body = resp.read()
                    return resp.status, (json.loads(body) if body else {})
            except urllib.error.HTTPError as err:
                if err.code in (429, 500, 502, 503, 504) and attempt < 4:
                    time.sleep(2 * (attempt + 1))
                    continue
                return err.code, {"error": err.read().decode(errors="replace")[:300]}
        return 0, {"error": "no response"}

    def list(self, path, key):
        items, cursor = [], ""
        while True:
            sep = "&" if "?" in path else "?"
            status, body = self.call("GET", f"{path}{sep}per_page=500" + (f"&cursor={cursor}" if cursor else ""))
            if status != 200:
                sys.exit(f"listing {path}: HTTP {status}: {body.get('error')}")
            items += body.get(key, [])
            cursor = body.get("meta", {}).get("links", {}).get("next", "")
            if not cursor:
                return items


# (what, list path, JSON key, delete path template, how to name one)
KINDS = [
    ("instance", "/instances", "instances", "/instances/{id}", lambda r: f"{r.get('label') or '(no label)'} {r.get('plan', '')}"),
    ("load balancer", "/load-balancers", "load_balancers", "/load-balancers/{id}", lambda r: r.get("label") or "(no label)"),
    ("block storage", "/blocks", "blocks", "/blocks/{id}", lambda r: f"{r.get('label') or '(no label)'} {r.get('size_gb', '?')} GB"),
    ("VPC", "/vpcs", "vpcs", "/vpcs/{id}", lambda r: r.get("description") or "(no description)"),
]


def find(vultr, prefix, everything):
    found = []
    for cluster in vultr.list("/kubernetes/clusters", "vke_clusters"):
        if everything or cluster.get("label", "").startswith(prefix):
            pools = len(cluster.get("node_pools") or [])
            found.append(("cluster", cluster["id"], f"{cluster.get('label')} in {cluster.get('region')}, {pools} node pool(s)",
                          f"/kubernetes/clusters/{cluster['id']}/delete-with-linked-resources"))
    if everything:
        for what, path, key, delete, name in KINDS:
            for r in vultr.list(path, key):
                found.append((what, r["id"], name(r), delete.format(id=r["id"])))
    return found


def cluster_pools(vultr, cluster_id):
    """The cluster's node pools, or None if they cannot be listed."""
    status, body = vultr.call("GET", f"/kubernetes/clusters/{cluster_id}/node-pools?per_page=500")
    return body.get("node_pools", []) if status == 200 else None


def pool_line(pool):
    return (f"node pool {pool.get('id')} ({pool.get('label')}, {pool.get('plan')}): {pool.get('status')},"
            f" {len(pool.get('nodes') or [])} node(s)")


def unblock(vultr, cluster_id, out=print):
    """Called when VKE refuses to delete a cluster because a node pool is not
    active. Delete the pools that are active, so that their nodes stop
    billing, and name the ones in the way."""
    pools = cluster_pools(vultr, cluster_id)
    if pools is None:
        out(f"  cluster {cluster_id}: could not list its node pools")
        return
    for pool in pools:
        if pool.get("status") != "active":
            out(f"  cluster {cluster_id}: IN THE WAY: {pool_line(pool)}. VKE deletes neither it nor the cluster until it is active.")
            continue
        status, body = vultr.call("DELETE", f"/kubernetes/clusters/{cluster_id}/node-pools/{pool['id']}")
        if status in (200, 204, 404):
            out(f"  cluster {cluster_id}: deleted active {pool_line(pool)}, so that it stops billing")
        else:
            out(f"  cluster {cluster_id}: deleting {pool_line(pool)}: HTTP {status}: {body.get('error')}")


def report_left(vultr, found, out):
    """Say plainly what could not be removed."""
    out(f"\nGAVE UP with {len(found)} item(s) left:")
    for what, rid, name, _ in found:
        out(f"  {what:<14} {rid}  {name}")
        if what != "cluster":
            continue
        pools = cluster_pools(vultr, rid) or []
        for pool in pools:
            out(f"      {pool_line(pool)}")
        if any(pool.get("status") != "active" for pool in pools):
            out("      A node pool that is not active blocks the cluster's deletion. If it stays that way, only Vultr\n"
                "      support can remove it: open a ticket naming the cluster and the node pool.")
        if any(pool.get("nodes") for pool in pools):
            out("      Node pools that list nodes may still be billing.")
        else:
            out("      No node pool lists a node. The control plane is free, so this cluster should cost nothing while it waits.")


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--prefix", default="karpenter-test", help="cluster label prefix in scope (default: karpenter-test)")
    parser.add_argument("--everything", action="store_true", help="also every instance, load balancer, volume and VPC; test-only accounts")
    parser.add_argument("--delete", action="store_true", help="delete what is found; without it, only list")
    parser.add_argument("--wait", type=int, default=600, help="seconds to keep retrying until the account is clean (default: 600)")
    args = parser.parse_args()

    key = os.environ.get("VULTR_API_KEY", "").strip()
    if not key:
        print("VULTR_API_KEY is not set", file=sys.stderr)
        return 2
    vultr = Vultr(key)

    if args.everything:
        status, body = vultr.call("GET", "/account")
        if status != 200:
            sys.exit(f"reading the account: HTTP {status}: {body.get('error')}")
        expected = os.environ.get("VULTR_TEST_ACCOUNT_EMAIL", "").strip().lower()
        actual = body.get("account", {}).get("email", "").strip().lower()
        if not expected or expected != actual:
            print("--everything needs VULTR_TEST_ACCOUNT_EMAIL set to the email of the account this key belongs to;\n"
                  "it is unset or names a different account, so nothing was touched.", file=sys.stderr)
            return 2

    found = find(vultr, args.prefix, args.everything)
    if not found:
        print("Nothing in scope.")
        return 0
    for what, rid, name, _ in found:
        print(f"{'would delete' if not args.delete else 'deleting':>12}  {what:<14} {rid}  {name}")
    if not args.delete:
        print(f"\n{len(found)} item(s) in scope. Nothing was deleted; pass --delete to delete them.")
        return 1

    # Deletes can be refused for a while: a node pool that is still pending
    # blocks its cluster, and a VPC cannot go before what is attached to it.
    deadline = time.time() + args.wait
    while True:
        for what, rid, name, path in found:
            status, body = vultr.call("DELETE", path)
            if status not in (200, 204, 404):
                print(f"  {what} {rid}: HTTP {status}: {body.get('error')}; will retry")
            if what == "cluster" and status == 409:
                unblock(vultr, rid)
        time.sleep(15)
        found = find(vultr, args.prefix, args.everything)
        if not found:
            print("Clean: nothing left in scope.")
            return 0
        if time.time() > deadline:
            break
        print(f"  {len(found)} item(s) still there; trying again")
    report_left(vultr, found, lambda line: print(line, file=sys.stderr))
    return 1


if __name__ == "__main__":
    sys.exit(main())
