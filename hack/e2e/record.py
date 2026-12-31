#!/usr/bin/env python3
"""Record what the cluster looks like while the live suite runs, and report
on it afterwards. Every scenario deletes its nodes when it ends, so what the
nodes were like can only be read while they exist.

  record.py watch run.jsonl      look every 15 seconds, until interrupted
  record.py report run.jsonl     say what was seen

The report covers, for each NodePool, the NodeClaims that were made, in
order, with their plans and how long each took to register and to be Ready;
which of them were slow to register, or were never seen to;
how Karpenter's estimate of a node's allocatable resources compares with
what the node reported; and VKE's own pods, other than those of DaemonSets,
that ran on Karpenter's nodes.

`watch` only reads: it runs `kubectl get` with the current KUBECONFIG. The
file holds names of nodes and pods; keep it out of the repository.
"""
import argparse
import datetime
import json
import re
import subprocess
import sys
import time

NODEPOOL = "karpenter.sh/nodepool"
TYPE = "node.kubernetes.io/instance-type"
# Nodes registered after 105 to 172 seconds in the live runs of 2026-12-31, but
# for a few that took between 4 and 13 minutes.
SLOW = 240
RESOURCES = ("cpu", "memory", "ephemeral-storage", "pods")
QUANTITY = re.compile(r"^(\d+(?:\.\d*)?|\.\d+)(m|k|M|G|T|P|E|Ki|Mi|Gi|Ti|Pi|Ei|[eE][+-]?\d{1,2})?$")
SCALE = {"m": 1e-3, "k": 1e3, "M": 1e6, "G": 1e9, "T": 1e12, "P": 1e15, "E": 1e18,
         "Ki": 2**10, "Mi": 2**20, "Gi": 2**30, "Ti": 2**40, "Pi": 2**50, "Ei": 2**60}


def quantity(text):
    """A Kubernetes quantity as a number, or None if it is not one."""
    m = QUANTITY.match(str(text or ""))
    if not m:
        return None
    number, suffix = float(m.group(1)), m.group(2) or ""
    if suffix in SCALE:
        return number * SCALE[suffix]
    return number * 10.0 ** int(suffix[1:]) if suffix else number


def since(object_, name):
    """When a condition became True, or None if it is not."""
    for c in object_.get("status", {}).get("conditions") or []:
        if c.get("type") == name and c.get("status") == "True":
            return c.get("lastTransitionTime")
    return None


def reduce(nodeclaims, nodes, pods):
    """Keep what the report needs from three lists of API objects."""
    out = {"nodeclaims": {}, "nodes": {}, "system_pods": []}
    for c in nodeclaims:
        labels = c["metadata"].get("labels") or {}
        out["nodeclaims"][c["metadata"]["name"]] = {
            "nodepool": labels.get(NODEPOOL, "?"), "type": labels.get(TYPE), "created": c["metadata"].get("creationTimestamp"),
            "registered": since(c, "Registered"), "ready": since(c, "Ready"),
            "node": c.get("status", {}).get("nodeName"), "allocatable": c.get("status", {}).get("allocatable") or {}}
    for n in nodes:
        labels = n["metadata"].get("labels") or {}
        if NODEPOOL in labels:
            out["nodes"][n["metadata"]["name"]] = {"allocatable": n.get("status", {}).get("allocatable") or {}}
    for p in pods:
        owners = [o.get("kind") for o in p["metadata"].get("ownerReferences") or []]
        node = p.get("spec", {}).get("nodeName")
        if p["metadata"].get("namespace") == "kube-system" and node in out["nodes"] and "DaemonSet" not in owners:
            out["system_pods"].append([p["metadata"]["name"], node])
    return out


def merge(looks):
    """Put many looks together: the last value seen of everything, except
    that a time once seen is kept (a node that stops being Ready was still
    Ready first)."""
    seen = {"nodeclaims": {}, "nodes": {}, "system_pods": set()}
    for look in looks:
        for name, claim in look["nodeclaims"].items():
            was = seen["nodeclaims"].setdefault(name, {})
            for key, value in claim.items():
                if key in ("registered", "ready"):
                    was[key] = was.get(key) or value
                elif value or key not in was:
                    was[key] = value
        for name, node in look["nodes"].items():
            if node["allocatable"] or name not in seen["nodes"]:
                seen["nodes"][name] = node
        seen["system_pods"].update(tuple(p) for p in look["system_pods"])
    return seen


def seconds(start, end):
    """The time between two timestamps, or None if one is missing."""
    if not start or not end:
        return None
    a, b = (datetime.datetime.fromisoformat(t.replace("Z", "+00:00")) for t in (start, end))
    return int((b - a).total_seconds())


def after(start, end):
    s = seconds(start, end)
    return "-" if s is None else f"{s} s"


def overestimates(claim, node):
    """The resources of which Karpenter expected more than the node has."""
    found = []
    for r in RESOURCES:
        estimate, real = quantity(claim["allocatable"].get(r)), quantity(node["allocatable"].get(r))
        if estimate is not None and real is not None and estimate > real:
            found.append(r)
    return found


def report(seen, out=sys.stdout):
    p = lambda *a: print(*a, file=out)
    claims = sorted(seen["nodeclaims"].items(), key=lambda kv: (kv[1]["nodepool"], kv[1]["created"] or "", kv[0]))
    p("NodeClaims, by NodePool, in the order they were made (times are after creation)")
    for name, c in claims:
        p(f"  {c['nodepool']:<20} {c['created'] or '-':<21} {c['type'] or '-':<18} registered {after(c['created'], c['registered']):<7}"
          f" ready {after(c['created'], c['ready']):<7} {name}")
    if not claims:
        p("  none seen")

    slow = [(name, seconds(c["created"], c["registered"])) for name, c in claims]
    p(f"\nSlow to register (more than {SLOW} s), and never seen to register")
    for name, s in slow:
        if s is None:
            p(f"  {name}: never seen to register; expected only if it was deleted early on purpose")
        elif s > SLOW:
            p(f"  {name}: SLOW NODE, registered after {s} s")
    if all(s is not None and s <= SLOW for _, s in slow):
        p("  none")

    p("\nAllocatable: Karpenter's estimate, then what the node reported")
    compared = 0
    for name, c in sorted(claims, key=lambda kv: kv[1]["type"] or ""):
        node = seen["nodes"].get(c["node"])
        if not node or not node["allocatable"]:
            continue
        compared += 1
        pairs = ", ".join(f"{r} {c['allocatable'].get(r, '?')} / {node['allocatable'].get(r, '?')}" for r in RESOURCES)
        over = overestimates(c, node)
        p(f"  {c['type'] or '-':<18} {pairs}" + (f"  <- ESTIMATE TOO HIGH: {', '.join(over)}" if over else ""))
    if not compared:
        p("  no node was seen with its NodeClaim")

    p("\nVKE's own pods on Karpenter's nodes, other than those of DaemonSets")
    pool_of = {c["node"]: c["nodepool"] for _, c in claims if c["node"]}
    for pod, node in sorted(seen["system_pods"], key=lambda x: (pool_of.get(x[1], "?"), x)):
        p(f"  {pool_of.get(node, '?'):<20} {pod}")
    if not seen["system_pods"]:
        p("  none seen")


def get(*what):
    out = subprocess.run(["kubectl", "get", *what, "-o", "json", "--request-timeout=20s"], check=True, capture_output=True, text=True)
    return json.loads(out.stdout).get("items", [])


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("command", choices=("watch", "report"))
    parser.add_argument("file")
    parser.add_argument("--every", type=float, default=15, help="seconds between looks (default 15)")
    args = parser.parse_args()

    if args.command == "report":
        with open(args.file, encoding="utf-8") as f:
            report(merge(json.loads(line) for line in f if line.endswith("\n")))
        return
    try:
        while True:
            try:
                look = reduce(get("nodeclaims.karpenter.sh"), get("nodes"), get("pods", "-A"))
                with open(args.file, "a", encoding="utf-8") as f:
                    f.write(json.dumps(look) + "\n")
            except (subprocess.CalledProcessError, ValueError) as err:
                print(f"could not look: {(getattr(err, 'stderr', None) or str(err)).strip()}", file=sys.stderr)
            time.sleep(args.every)
    except KeyboardInterrupt:
        pass


if __name__ == "__main__":
    main()
