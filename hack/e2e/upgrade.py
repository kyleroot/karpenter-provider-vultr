#!/usr/bin/env python3
"""Upgrade the Kubernetes version of a test cluster, and record what happens
to its nodes meanwhile. See run E in test/e2e/PLAN.md.

  upgrade.py targets                    the versions VKE offers this cluster
  upgrade.py start VERSION              start the upgrade; there is no way back
  upgrade.py watch FILE --target VERSION   look every 10 seconds until it is over
  upgrade.py report FILE                say what was seen, in order

`start` SPENDS MONEY: VKE replaces the cluster's nodes. It refuses unless the
cluster has the test's name (E2E_LABEL, default karpenter-test-e2e), VKE offers
the version, and the cluster and all its node pools are active. It asks once.
If the answer is lost, look at the cluster before asking again.

`watch` only reads. It ends with exit status 0 once nothing is left to do and
the same instances and NodeClaims have been there for --settle seconds, and
with 1 at --limit, naming what is left to do. Start it before the upgrade: it
does not count as over while the cluster has its old version.

Reads VULTR_API_KEY and VKE_CLUSTER_ID from the environment, and the cluster
with kubectl. The file holds ids and names; keep it out of the repository.
"""
import argparse
import http.client
import json
import os
import re
import subprocess
import sys
import time
import urllib.error
import urllib.request

import pools as vke

API = "https://api.vultr.com/v2/kubernetes/clusters/"
NUMBERS = re.compile(r"^v?(\d+)\.(\d+)\.(\d+)")
KINDS = "nodes,nodeclaims.karpenter.sh,deployments.apps,pods,poddisruptionbudgets.policy"


def call(method, path, payload=None):
    req = urllib.request.Request(API + os.environ["VKE_CLUSTER_ID"].strip() + path, method=method,
                                 data=None if payload is None else json.dumps(payload).encode(), headers={
                                     "Authorization": "Bearer " + os.environ["VULTR_API_KEY"].strip(),
                                     "User-Agent": "karpenter-provider-vultr-e2e", "Content-Type": "application/json"})
    with urllib.request.urlopen(req, timeout=60) as resp:
        body = resp.read()
        return json.loads(body) if body else {}


def same_version(a, b):
    """Whether two versions are the same Kubernetes: the kubelet says v1.36.8
    where VKE says v1.36.8+1."""
    a, b = NUMBERS.match(a or ""), NUMBERS.match(b or "")
    return bool(a and b) and a.groups() == b.groups()


def objections(cluster, offered, version, label):
    """Why the upgrade is not to be started, or an empty list."""
    out = []
    if cluster.get("label") != label:
        out.append(f"the cluster is named {cluster.get('label')!r}, not {label!r}")
    if version not in offered:
        out.append(f"VKE does not offer {version} to this cluster; it offers: {', '.join(offered) or 'nothing'}")
    if cluster.get("status") != "active":
        out.append(f"the cluster is {cluster.get('status')}")
    return out + vke.not_ready(cluster.get("node_pools") or [])


def start(version, label):
    cluster = call("GET", "")["vke_cluster"]
    against = objections(cluster, call("GET", "/available-upgrades").get("available_upgrades") or [], version, label)
    if against:
        print("NOT STARTED:\n  " + "\n  ".join(against), file=sys.stderr)
        return 1
    asked = time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())
    try:
        call("POST", "/upgrades", {"upgrade_version": version})
    except (OSError, http.client.HTTPException, ValueError) as err:
        if isinstance(err, urllib.error.HTTPError):
            answer = f"HTTP {err.code}: {err.read().decode(errors='replace')[:500]}"
            if err.code < 500:
                print(f"{asked} VKE refused the upgrade with {answer}", file=sys.stderr)
                return 1
            err = answer
        print(f"{asked} NO CLEAR ANSWER ({err}). The upgrade may have started: look at the cluster, and do not ask again yet.", file=sys.stderr)
        return 1
    print(f"{asked} VKE accepted the upgrade from {cluster.get('version')} to {version}")
    return 0


def reduce_cluster(cluster):
    """Keep what the report needs of VKE's answer."""
    return {"status": cluster.get("status"), "version": cluster.get("version"), "pools": {
        p["id"]: {"label": p.get("label"), "status": p.get("status"), "size": p.get("node_quantity"),
                  "forced": p.get("allow_forced_replacement"), "managed": bool(vke.managed([p])), "nodes": {n["id"]: n.get("status") for n in p.get("nodes") or []}}
        for p in cluster.get("node_pools") or []}}


def reduce_objects(items):
    """Keep what the report needs of the cluster's objects."""
    out = {"nodes": {}, "claims": {}, "deployments": {}, "pods": {}, "budgets": {}}
    ready = lambda o: any(c.get("type") == "Ready" and c.get("status") == "True" for c in o.get("status", {}).get("conditions") or [])
    instance = lambda text: (text or "").removeprefix("vultr://")
    for o in items:
        meta, spec, status = o["metadata"], o.get("spec") or {}, o.get("status") or {}
        name = meta["name"]
        if o["kind"] == "Node":
            out["nodes"][name] = {"id": instance(spec.get("providerID")), "version": (status.get("nodeInfo") or {}).get("kubeletVersion"),
                                  "ready": ready(o), "cordoned": bool(spec.get("unschedulable")),
                                  "taints": sorted(t["key"] for t in spec.get("taints") or [])}
        elif o["kind"] == "NodeClaim":
            out["claims"][name] = {"id": instance(status.get("providerID")), "deleting": "deletionTimestamp" in meta}
        elif o["kind"] == "Deployment":
            out["deployments"][name] = [status.get("readyReplicas") or 0, spec.get("replicas", 1)]
        elif o["kind"] == "Pod":
            out["pods"][name] = {"node": spec.get("nodeName"), "ready": ready(o)}
        elif o["kind"] == "PodDisruptionBudget":
            out["budgets"][name] = status.get("disruptionsAllowed")
    return out


def look():
    """What Vultr and the cluster say now. Either is None if it did not
    answer, which is not the same as having nothing."""
    out = {"at": time.time(), "vke": None, "kube": None}
    try:
        out["vke"] = reduce_cluster(call("GET", "")["vke_cluster"])
    except vke.ERRORS as err:
        print(f"Vultr did not answer: {err}", file=sys.stderr)
    try:
        done = subprocess.run(["kubectl", "--request-timeout=20s", "-n", "default", "get", KINDS, "-o", "json"],
                              check=True, capture_output=True, text=True, timeout=60)
        out["kube"] = reduce_objects(json.loads(done.stdout)["items"])
    except vke.ERRORS as err:
        print(f"the cluster did not answer: {(getattr(err, 'stderr', None) or str(err)).strip()}", file=sys.stderr)
    return out


def left_to_do(seen, target):
    """What still has to happen before the upgrade is over, by one look."""
    cloud, kube = seen["vke"], seen["kube"]
    if cloud is None or kube is None:
        return [who + " did not answer" for who, answer in (("Vultr", cloud), ("the cluster", kube)) if answer is None]
    out = []
    if cloud["version"] != target or cloud["status"] != "active":
        out.append(f"the cluster is {cloud['status']} on {cloud['version']}")
    by_id, claimed = {}, {}
    for name, node in kube["nodes"].items():
        by_id.setdefault(node["id"], []).append(name)
    for name, claim in kube["claims"].items():
        claimed.setdefault(claim["id"], []).append(name)
        if claim["deleting"]:
            out.append(f"NodeClaim {name} is being deleted")
    instances, managed = set(), set()
    for pool in cloud["pools"].values():
        if pool["status"] != "active" or pool["size"] != len(pool["nodes"]):
            out.append(f"node pool {pool['label']} is {pool['status']} with {len(pool['nodes'])} of {pool['size']} node(s)")
        for i, status in pool["nodes"].items():
            instances.add(i)
            if status != "active":
                out.append(f"instance {i} is {status}")
            if pool["managed"]:
                managed.add(i)
                if len(claimed.get(i, [])) != 1:
                    out.append(f"instance {i} has {len(claimed.get(i, []))} NodeClaims")
            if len(by_id.get(i, [])) != 1:
                out.append(f"instance {i} has {len(by_id.get(i, []))} Nodes")
    for name, node in kube["nodes"].items():
        if node["id"] not in instances:
            out.append(f"Node {name} has no instance")
        if not same_version(node["version"], target):
            out.append(f"Node {name} runs {node['version']}")
        if not node["ready"] or node["cordoned"]:
            out.append(f"Node {name} is {'cordoned' if node['ready'] else 'not Ready'}")
    for name, claim in kube["claims"].items():
        if claim["id"] not in managed:
            out.append(f"NodeClaim {name} has no instance")
    for name, (up, want) in kube["deployments"].items():
        if up != want:
            out.append(f"Deployment {name} has {up} of {want} pods ready")
    return out


def held(seen):
    """The instances and NodeClaims of a look, to see whether they change."""
    return ({i for p in seen["vke"]["pools"].values() for i in p["nodes"]}, set(seen["kube"]["claims"]))


def watch(path, target, limit, settle, every):
    began, since, was = time.time(), None, None
    while True:
        seen = look()
        with open(path, "a", encoding="utf-8") as f:
            f.write(json.dumps(seen) + "\n")
        left, now = left_to_do(seen, target), time.time()
        if left:
            since = None
        elif since is None or held(seen) != was:
            since, was = now, held(seen)
        elif now - since >= settle:
            print(f"over: nothing left to do, and no change for {int(now - since)} seconds")
            return 0
        if now - began >= limit:
            print(f"NOT OVER after {limit} seconds. Left to do:" if left else f"NOT SETTLED after {limit} seconds", file=sys.stderr)
            for line in left:
                print("  " + line, file=sys.stderr)
            return 1
        time.sleep(every)


def flat(seen):
    """A look as {what: how it is}, from which changes are read."""
    out = {}
    if seen["vke"] is not None:
        out["cluster"] = f"{seen['vke']['status']} {seen['vke']['version']}"
        for i, p in seen["vke"]["pools"].items():
            out[f"pool {p['label']} ({i})"] = f"{p['status']} size={p['size']} allow_forced_replacement={p['forced']}"
            out.update({f"instance {n} in {p['label']}": status for n, status in p["nodes"].items()})
    if seen["kube"] is not None:
        for name, n in seen["kube"]["nodes"].items():
            out[f"Node {name}"] = " ".join([str(n["version"]), "Ready" if n["ready"] else "NotReady"] + ["cordoned"] * n["cordoned"] + n["taints"]
                                           + [f"instance={n['id']}"])
        for name, c in seen["kube"]["claims"].items():
            out[f"NodeClaim {name}"] = ("deleting " if c["deleting"] else "") + f"instance={c['id'] or '-'}"
        for name, (up, want) in seen["kube"]["deployments"].items():
            out[f"Deployment {name}"] = f"{up} of {want} ready"
        for name, p in seen["kube"]["pods"].items():
            out[f"Pod {name}"] = f"{'ready' if p['ready'] else 'not ready'} on {p['node'] or '-'}"
        for name, allowed in seen["kube"]["budgets"].items():
            out[f"PodDisruptionBudget {name}"] = f"allows {allowed}"
    return out


def report(looks, out=sys.stdout):
    p = lambda *a: print(*a, file=out)
    if not looks:
        p("nothing was recorded")
        return
    began = looks[0]["at"]
    p("What changed, in seconds after the first look, which was at", time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(began)))
    last = {"vke": None, "kube": None}
    silent = {"vke": [], "kube": []}  # [from, to] of each time without an answer
    known, quiet = {}, dict.fromkeys(silent)
    least, claims, most, first_claims = {}, set(), 0, None
    for seen in looks:
        t = int(seen["at"] - began)
        for who, called in (("vke", "Vultr"), ("kube", "the cluster")):
            if seen[who] is None and quiet[who] is None:
                quiet[who] = t
                p(f"  {t:>6}  {called} does not answer")
            elif seen[who] is not None:
                if quiet[who] is not None:
                    silent[who].append(t - quiet[who])
                    quiet[who] = None
                    p(f"  {t:>6}  {called} answers again")
                last[who] = seen[who]
        now = flat(last)  # what did not answer is as it was last seen
        for what in sorted(known.keys() | now.keys()):
            if known.get(what) != now.get(what):
                p(f"  {t:>6}  {what}: {now.get(what, 'gone')}")
        known = now
        if seen["kube"] is not None:
            for name, (up, want) in seen["kube"]["deployments"].items():
                least[name] = min(least.get(name, (up, want)), (up, want), key=lambda x: (x[0] - x[1], x[0]))
            first_claims = set(seen["kube"]["claims"]) if first_claims is None else first_claims
            claims |= set(seen["kube"]["claims"])
        if seen["vke"] is not None:
            most = max(most, sum(len(pool["nodes"]) for pool in seen["vke"]["pools"].values()))
    end = int(looks[-1]["at"] - began)
    p("\nIn short")
    first = next((s["vke"] for s in looks if s["vke"]), None)
    if first:
        p(f"  instances: {sum(len(x['nodes']) for x in first['pools'].values())} at first, {most} at most")
    if first_claims is not None:
        p(f"  NodeClaims: {len(first_claims)} at first, {len(claims - first_claims)} made since")
    for name, (up, want) in sorted(least.items()):
        p(f"  Deployment {name}: at worst {up} of {want} pods ready")
    for who, called in (("vke", "Vultr"), ("kube", "the cluster")):
        gaps = silent[who] + ([end - quiet[who]] if quiet[who] is not None else [])
        p(f"  {called} left {len(gaps)} time(s) without an answer, the longest for {max(gaps, default=0)} s")


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = parser.add_subparsers(dest="command", required=True)
    sub.add_parser("targets")
    sub.add_parser("start").add_argument("version")
    w = sub.add_parser("watch")
    w.add_argument("file")
    w.add_argument("--target", required=True, help="the version the cluster is to have, as VKE writes it")
    w.add_argument("--limit", type=float, default=5400, help="seconds to watch at most (default 5400)")
    w.add_argument("--settle", type=float, default=900, help="seconds without a change before it counts as over (default 900)")
    w.add_argument("--every", type=float, default=10, help="seconds between looks (default 10)")
    sub.add_parser("report").add_argument("file")
    args = parser.parse_args()
    if args.command == "report":
        with open(args.file, encoding="utf-8") as f:
            report([json.loads(line) for line in f if line.endswith("\n")])
        return 0
    if not os.environ.get("VULTR_API_KEY", "").strip() or not os.environ.get("VKE_CLUSTER_ID", "").strip():
        sys.exit("VULTR_API_KEY and VKE_CLUSTER_ID must be set")
    if args.command == "watch":
        return watch(args.file, args.target, args.limit, args.settle, args.every)
    try:
        if args.command == "start":
            return start(args.version, os.environ.get("E2E_LABEL") or "karpenter-test-e2e")
        print("\n".join(call("GET", "/available-upgrades").get("available_upgrades") or ["none: the cluster has the newest version"]))
        return 0
    except (OSError, http.client.HTTPException, ValueError, KeyError) as err:
        sys.exit(f"could not ask Vultr, and started nothing: {err}")


if __name__ == "__main__":
    try:
        sys.exit(main())
    except KeyboardInterrupt:
        sys.exit(130)
