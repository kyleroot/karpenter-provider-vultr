#!/usr/bin/env python3
"""Find, and optionally delete, what tests left behind in a Vultr account.

By default this only LISTS. Nothing is deleted without --delete.

Two scopes:

  default       VKE clusters whose label starts with --prefix (default
                "karpenter-test"), deleted together with the node pools,
                load balancers and block storage linked to them. Also the
                networks (VPCs) whose description starts with --prefix, as
                hack/test-cluster names its own, and their NAT Gateways.
                These are deleted only once the cluster of that name is gone.

  --everything  Additionally every instance, load balancer, block storage
                volume, NAT Gateway and VPC in the account. For an account used ONLY for
                testing. It refuses to run unless VULTR_TEST_ACCOUNT_EMAIL is
                set and equals the email of the account the key belongs to,
                so that it cannot empty the wrong account by mistake.

With --network-of CLUSTER_ID, either scope also has the private network that
VKE made for that one cluster. It stayed behind when a cluster was destroyed
on 2026-12-26. It is known by its description, which must be exactly
"VKE-Network-" and the cluster's id, and is left alone as long as the account
lists the cluster.

The API key is read from the VULTR_API_KEY environment variable.

A cluster that holds a node pool which is not yet active cannot be deleted
(VKE answers 409). With --delete, the node pools of such a cluster that are
active are deleted one by one, so that their nodes stop billing, and the
pools in the way are named. One that never becomes active is for Vultr
support to remove. The script stops after --wait seconds and then says what is
left, what Vultr last answered about it, and what else the account holds.

Exit status: 0 if nothing is left in scope, 1 if something is (which is
always the case for a listing that finds something), 2 on a usage error.
"""
import argparse
import http.client
import json
import os
import re
import sys
import time
import urllib.error
import urllib.request

API = "https://api.vultr.com/v2"


class APIError(Exception):
    """The API could not be asked what is there."""

    def __init__(self, message, status=0):
        super().__init__(message)
        self.status = status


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
            except (OSError, http.client.HTTPException, ValueError) as err:
                # No usable answer: a timeout, a lost connection, a body that
                # is not JSON. One more try, since each may take 90 seconds.
                if attempt < 1:
                    time.sleep(2)
                    continue
                return 0, {"error": str(err) or type(err).__name__}
        return 0, {"error": "no response"}

    def list(self, path, key):
        items, cursor = [], ""
        while True:
            sep = "&" if "?" in path else "?"
            status, body = self.call("GET", f"{path}{sep}per_page=500" + (f"&cursor={cursor}" if cursor else ""))
            if status != 200:
                raise APIError(f"listing {path}: {answer(status, body)}", status)
            items += body.get(key) or []
            cursor = body.get("meta", {}).get("links", {}).get("next", "")
            if not cursor:
                return items


def answer(status, body):
    """What the API said, for a message."""
    return f"HTTP {status}: {body.get('error')}" if status else f"no answer: {body.get('error')}"


# (what, list path, JSON key, delete path template, how to name one)
KINDS = [
    ("instance", "/instances", "instances", "/instances/{id}", lambda r: f"{r.get('label') or '(no label)'} {r.get('plan', '')}"),
    ("load balancer", "/load-balancers", "load_balancers", "/load-balancers/{id}", lambda r: r.get("label") or "(no label)"),
    ("block storage", "/blocks", "blocks", "/blocks/{id}", lambda r: f"{r.get('label') or '(no label)'} {r.get('size_gb', '?')} GB"),
    ("VPC", "/vpcs", "vpcs", "/vpcs/{id}", lambda r: r.get("description") or "(no description)"),
]


CLUSTER_ID = re.compile(r"[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}")


def network(vultr, vpc, name):
    """A VPC and, before it, its NAT Gateways, which bill on their own."""
    path = f"/vpcs/{vpc['id']}"
    try:
        gateways = vultr.list(path + "/nat-gateway", "nat_gateways")
    except APIError as err:
        if err.status != 404:
            raise
        gateways = []  # the VPC has gone since it was listed
    return [("NAT gateway", g["id"], f"{g.get('label') or '(no label)'} in VPC {vpc['id']}", f"{path}/nat-gateway/{g['id']}")
            for g in gateways] + [("VPC", vpc["id"], name, path)]


def find(vultr, prefix, everything, network_of=None):
    """What is in scope, as (what, id, name, path to delete it by). The path
    is None for a network that a cluster is still using, going by its name:
    the cluster's label, or the name VKE gives."""
    found = []
    clusters = vultr.list("/kubernetes/clusters", "vke_clusters")
    used = {c.get("label") for c in clusters} | {"VKE-Network-" + c["id"] for c in clusters}

    def held(vpc, name):
        wait = vpc.get("description") and vpc["description"] in used
        return [(*item, None if wait else path) for *item, path in network(vultr, vpc, name)]
    for cluster in clusters:
        if everything or cluster.get("label", "").startswith(prefix):
            pools = len(cluster.get("node_pools") or [])
            found.append(("cluster", cluster["id"], f"{cluster.get('label')} in {cluster.get('region')}, {pools} node pool(s)",
                          f"/kubernetes/clusters/{cluster['id']}/delete-with-linked-resources"))
    if everything:
        for what, path, key, delete, name in KINDS:
            for r in vultr.list(path, key):
                if what == "VPC":
                    found += held(r, name(r))
                else:
                    found.append((what, r["id"], name(r), delete.format(id=r["id"])))
    else:
        gone = network_of and all(cluster["id"] != network_of for cluster in clusters)
        for r in vultr.list("/vpcs", "vpcs"):
            description = r.get("description") or ""
            if gone and description == "VKE-Network-" + network_of:
                found += network(vultr, r, f"{description}, the network of a cluster that is gone")
            elif description.startswith(prefix):
                found += held(r, description)
    return found


def cluster_pools(vultr, cluster_id):
    """The cluster's node pools, or None if they cannot be listed."""
    status, body = vultr.call("GET", f"/kubernetes/clusters/{cluster_id}/node-pools?per_page=500")
    return body.get("node_pools", []) if status == 200 else None


def pool_line(pool):
    nodes = pool.get("nodes") or []
    which = ": " + ", ".join(f"{n.get('id', '?')} {n.get('status', '?')}" for n in nodes) if nodes else ""
    return (f"node pool {pool.get('id')} ({pool.get('label')}, {pool.get('plan')}): {pool.get('status')},"
            f" {len(nodes)} node(s){which}")


def unblock(vultr, cluster_id, out=print):
    """Called when VKE refuses to delete a cluster because a node pool is not
    active. Delete the pools that are active, so that their nodes stop
    billing, and name the ones in the way. Returns what VKE answered about
    each active pool it refused to delete, by pool id."""
    refused = {}
    pools = cluster_pools(vultr, cluster_id)
    if pools is None:
        out(f"  cluster {cluster_id}: could not list its node pools")
        return refused
    for pool in pools:
        if pool.get("status") != "active":
            out(f"  cluster {cluster_id}: IN THE WAY: {pool_line(pool)}. VKE deletes neither it nor the cluster until it is active.")
            continue
        status, body = vultr.call("DELETE", f"/kubernetes/clusters/{cluster_id}/node-pools/{pool['id']}")
        if status in (200, 204, 404):
            out(f"  cluster {cluster_id}: deleted active {pool_line(pool)}, so that it stops billing")
        else:
            refused[pool["id"]] = answer(status, body)
            out(f"  cluster {cluster_id}: deleting {pool_line(pool)}: {refused[pool['id']]}")
    return refused


def report_rest(vultr, out):
    """List what else the account holds. A cluster's label does not reach its
    instances, load balancers and volumes, so whose they are is not known."""
    out("\nThe account also holds these. They were not touched, and may have nothing to do with the tests:")
    empty = True
    for what, path, key, _, name in KINDS:
        try:
            resources = vultr.list(path, key)
            lines = [(w, rid, n) for r in resources for w, rid, n, _ in
                     (network(vultr, r, name(r)) if what == "VPC" else [(what, r["id"], name(r), None)])]
        except APIError as err:
            out(f"  {what:<14} NOT KNOWN: {err}")
            empty = False
            continue
        for w, rid, n in lines:
            out(f"  {w:<14} {rid}  {n}")
            empty = False
    if empty:
        out("  nothing: no instance, load balancer, block storage volume, NAT Gateway or VPC")


def report_left(vultr, found, out, refused=None):
    """Say plainly what could not be removed. `refused` holds the API's last
    answer to a delete, by the id of the cluster, node pool or resource."""
    refused = refused or {}
    out(f"\nGAVE UP with {len(found)} item(s) left:")
    for what, rid, name, _ in found:
        out(f"  {what:<14} {rid}  {name}")
        if rid in refused:
            out(f"      last answer to deleting it: {refused[rid]}")
        if what != "cluster":
            continue
        pools = cluster_pools(vultr, rid)
        if pools is None:
            out("      Its node pools could not be listed, so what they hold is not known. They may still be billing.")
            continue
        for pool in pools:
            out(f"      {pool_line(pool)}")
            if pool.get("id") in refused:
                out(f"        last answer to deleting it: {refused[pool['id']]}")
        if any(pool.get("status") != "active" for pool in pools):
            out("      A node pool that is not active blocks the cluster's deletion. If it stays that way, only Vultr\n"
                "      support can remove it: open a ticket naming the cluster and the node pool.")
        elif any(pool.get("id") in refused for pool in pools):
            out("      VKE refuses to delete a node pool that it reports as active. If running this again does not help, open a\n"
                "      ticket with Vultr support naming the cluster and the node pool.")
        if any(pool.get("nodes") for pool in pools):
            out("      Node pools that list nodes may still be billing.")
        else:
            out("      No node pool lists a node. The control plane is free, so this cluster should cost nothing while it waits.")


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--prefix", default="karpenter-test", help="cluster label prefix in scope (default: karpenter-test)")
    parser.add_argument("--everything", action="store_true", help="also every instance, load balancer, volume, NAT Gateway and VPC; test-only accounts")
    parser.add_argument("--network-of", metavar="CLUSTER_ID", help="also the private network VKE made for this cluster, once the cluster is gone")
    parser.add_argument("--delete", action="store_true", help="delete what is found; without it, only list")
    parser.add_argument("--wait", type=int, default=600, help="seconds to keep retrying until the account is clean (default: 600)")
    args = parser.parse_args()
    if args.network_of is not None and not CLUSTER_ID.fullmatch(args.network_of):
        parser.error(f"--network-of needs a cluster's id, not {args.network_of!r}")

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

    try:
        found = find(vultr, args.prefix, args.everything, args.network_of)
    except APIError as err:
        sys.exit(f"What is on the account is NOT KNOWN: {err}")
    if not found:
        print("Nothing in scope.")
        return 0
    for what, rid, name, path in found:
        print(f"{'would delete' if not args.delete else 'deleting' if path else 'later':>12}  {what:<14} {rid}  {name}")
        if what == "cluster" and not args.delete:
            pools = cluster_pools(vultr, rid)
            for line in ["its node pools could not be listed"] if pools is None else map(pool_line, pools):
                print(f"{'':>12}    {line}")
    if not args.delete:
        print(f"\n{len(found)} item(s) in scope. Nothing was deleted; pass --delete to delete them.")
        return 1

    # Deletes can be refused for a while: a node pool that is still pending
    # blocks its cluster, and a VPC cannot go before what is attached to it.
    deadline = time.time() + args.wait
    while True:
        refused, unknown = {}, None
        for what, rid, name, path in found:
            if path is None:
                continue  # a cluster may still need it; next time round
            status, body = vultr.call("DELETE", path)
            if status not in (200, 204, 404):
                refused[rid] = answer(status, body)
                print(f"  {what} {rid}: {refused[rid]}; will retry")
            if what == "cluster" and status == 409:
                refused.update(unblock(vultr, rid))
        time.sleep(15)
        try:
            found = find(vultr, args.prefix, args.everything, args.network_of)
        except APIError as err:
            unknown = err  # keep the last list, and ask again
        if not found:
            print("Clean: nothing left in scope.")
            return 0
        if time.time() > deadline:
            break
        print(f"  {unknown}; trying again" if unknown else f"  {len(found)} item(s) still there; trying again")

    def say(line):
        print(line, file=sys.stderr)

    if unknown:
        say(f"\nThe account could not be listed at the end ({unknown}). What follows is from the last list that worked.")
    report_left(vultr, found, say, refused)
    if not args.everything:
        report_rest(vultr, say)
    return 1


if __name__ == "__main__":
    sys.exit(main())
