#!/usr/bin/env python3
"""Launch chosen Vultr plans as Karpenter nodes, each once, and compare every
node with what the provider predicted for it. `run` SPENDS MONEY. Use it
through hack/e2e/survey.sh, which makes the cluster and always destroys it.

  survey-run.py run --per-size --max-hourly 1 --max-total 10 results.jsonl
  survey-run.py run --plans A,B --max-total 2 results.jsonl
  survey-run.py report results.jsonl
  survey-run.py labels NODEPOOL    say which labels VKE set on its nodes, and
                                   which only Karpenter did

`run` launches nothing unless it is told which plans (--plans or
--max-hourly), and the most that all the nodes may cost together
(--max-total, which does not count the system node). Before each launch it
reads prices and stock again, and stops when that node, taken at its longest,
could pass the total. It looks after at most three nodes at a time, gives
each 20 minutes to be ready, removes it as soon as it is measured, and stops
launching when one does not go or when three in a row were never ready.

Every launch and every result is written to the file at once. Run again with
the same file, it counts what was spent before and goes on with the plans
that have no launch there; --again also repeats those whose launch gave no
measurement. A plan that is out of stock or refused is recorded as not
tested, costs nothing, and is tried again.

However it ends, it removes its nodes and checks on Vultr's side that no node
pool of its own is left.

Needs KUBECONFIG, VKE_CLUSTER_ID, VULTR_API_KEY, and the VultrNodeClass e2e.

Exit status: 0 if every chosen plan has a measurement and nothing is left; 1
if not; 2 on wrong usage.
"""
import argparse
import datetime
import http.client
import json
import math
import os
import signal
import subprocess
import sys
import time

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import pools as vke  # noqa: E402
import record  # noqa: E402
import survey  # noqa: E402

PREFIX = "e2e-survey-"
AT_ONCE = 3
POLL = 15
POOL_LIMIT = 300      # for a node pool to appear on Vultr's side
READY_LIMIT = 1200    # from the launch, for the node to be ready
REMOVE_LIMIT = 900    # for the node pool to go; it cannot while it is pending
FAILURES = 3          # nodes in a row that were never ready
RESOURCES = ("cpu", "memory", "ephemeral-storage", "pods", "nvidia.com/gpu")
# What VKE sets on a node by itself, and the provider predicts.
VKE_LABELS = ("node.kubernetes.io/instance-type", "topology.kubernetes.io/region", "node.kubernetes.io/kube-proxy-ds-ready",
              "vke.vultr.com/gpu", "vke.vultr.com/private-only-node", "vultr.com/baremetal")
# Of these, the ones Karpenter sets when the node registers, before Vultr's
# cloud controller manager comes to them (seen 2026-12-30, VKE v1.36.8 in ord).
KARPENTER_FIRST = {"node.kubernetes.io/instance-type", "topology.kubernetes.io/region"}
ERRORS = (OSError, http.client.HTTPException, ValueError, KeyError, subprocess.SubprocessError)


def hours(seconds):
    """The hours billed: every one that has started."""
    return max(1, math.ceil(seconds / 3600))


def label_origins(node):
    """For each of VKE_LABELS on the node, whether VKE set the value it has.

    Karpenter copies its predicted labels onto a node when it registers, so
    the value alone shows nothing. The API server records who set each field,
    and a writer that leaves a value as it was does not become its owner. So
    a label that belongs to the writer of karpenter.sh/registered was missing
    or different before Karpenter wrote it."""
    owners = {}
    for entry in node["metadata"].get("managedFields") or []:
        fields = ((entry.get("fieldsV1") or {}).get("f:metadata") or {}).get("f:labels") or {}
        for field in fields:
            owners.setdefault(field.removeprefix("f:"), set()).add(entry.get("manager"))
    karpenter = owners.get("karpenter.sh/registered", set())
    labels = node["metadata"].get("labels") or {}
    out = {}
    for name in VKE_LABELS:
        if name not in labels:
            out[name] = "absent"
        elif not karpenter or name not in owners:
            out[name] = "not known"
        else:
            out[name] = "karpenter" if owners[name] & karpenter else "vke"
    return out


def not_vkes(origins):
    """The labels that Karpenter set though VKE was expected to."""
    return [name for name, origin in origins.items() if origin == "karpenter" and name not in KARPENTER_FIRST]


def is_true(object_, condition):
    return any(c.get("type") == condition and c.get("status") == "True" for c in object_.get("status", {}).get("conditions") or [])


def measure(claim, node):
    """What a result keeps of a node that is ready."""
    pick = lambda o, field: {r: (o.get("status", {}).get(field) or {}).get(r) for r in RESOURCES}
    labels = node["metadata"].get("labels") or {}
    return {
        "predicted": {f: pick(claim, f) for f in ("capacity", "allocatable")},
        "actual": {f: pick(node, f) for f in ("capacity", "allocatable")},
        "labels": {k: [labels.get(k), origin] for k, origin in label_origins(node).items()},
        "registered_s": seconds(claim, "Registered"), "ready_s": seconds(claim, "Initialized"),
    }


def seconds(claim, condition):
    start, end = claim["metadata"].get("creationTimestamp"), record.since(claim, condition)
    if not start or not end:
        return None
    a, b = (datetime.datetime.fromisoformat(t.replace("Z", "+00:00")) for t in (start, end))
    return int((b - a).total_seconds())


def objects(name, plan):
    """The NodePool that allows this one plan, and a pod that needs a node of it."""
    taint = {"key": "e2e.karpenter.ksroot.com/test", "value": "true", "effect": "NoSchedule"}
    return {"apiVersion": "v1", "kind": "List", "items": [
        {"apiVersion": "karpenter.sh/v1", "kind": "NodePool", "metadata": {"name": name}, "spec": {
            "template": {"spec": {
                "nodeClassRef": {"group": "karpenter.ksroot.com", "kind": "VultrNodeClass", "name": "e2e"},
                "requirements": [
                    {"key": "karpenter.sh/capacity-type", "operator": "In", "values": ["on-demand"]},
                    {"key": "node.kubernetes.io/instance-type", "operator": "In", "values": [plan["id"]]}],
                "expireAfter": "Never", "terminationGracePeriod": "2m", "taints": [taint]}},
            "limits": {"cpu": str(plan["vcpu_count"])},
            "disruption": {"consolidationPolicy": "WhenEmpty", "consolidateAfter": "Never"}}},
        {"apiVersion": "v1", "kind": "Pod", "metadata": {"name": name, "namespace": "default"}, "spec": {
            "terminationGracePeriodSeconds": 0, "nodeSelector": {"karpenter.sh/nodepool": name},
            "tolerations": [{"key": taint["key"], "operator": "Exists"}],
            "containers": [{"name": "pause", "image": "registry.k8s.io/pause:3.10",
                            "resources": {"requests": {"cpu": "50m", "memory": "32Mi"}}}]}}]}


def on_vultr(all_pools, owners):
    """The survey's NodePools that VKE has a node or a node pool for. A node
    says itself only which plan it is, and each NodePool of the survey allows
    one plan: so a node that no NodeClaim has, or a node pool that lists
    none, is taken for that of the survey's NodePool for its plan."""
    names = set()
    for pool in vke.managed(all_pools):
        for node in pool.get("nodes") or [{}]:
            names.add(owners.get(node.get("id"), (PREFIX + pool.get("plan", ""),))[0])
    return {n for n in names if n.startswith(PREFIX)}


class World:
    """Everything outside: Vultr, the cluster, the clock."""

    def __init__(self, cluster, key):
        self.cluster, self.key = cluster, key

    now = staticmethod(time.time)
    sleep = staticmethod(time.sleep)

    @staticmethod
    def kubectl(*args, **more):
        return subprocess.run(["kubectl", "--request-timeout=20s", *args], check=True, capture_output=True, text=True, timeout=60, **more).stdout

    def region(self):
        return self.kubectl("get", "vultrnodeclass", "e2e", "-o", "jsonpath={.status.region}").strip()

    @staticmethod
    def offers(region):
        """The plan list and the ids in stock in the region, now."""
        plans = survey.get("/plans?per_page=500")["plans"]
        return plans, set(survey.get(f"/regions/{region}/availability").get("available_plans") or [])

    def pools(self):
        """The names of the survey's NodePools that have a node on Vultr's side."""
        return on_vultr(vke.pools(self.cluster, self.key), vke.claims())

    def nodepools(self):
        """The survey's NodePools and those of its NodeClaims, in the cluster."""
        names = self.kubectl("get", "nodepools.karpenter.sh", "-o", "jsonpath={.items[*].metadata.name}").split()
        names += self.kubectl("get", "nodeclaims.karpenter.sh", "-o", r"jsonpath={.items[*].metadata.labels.karpenter\.sh/nodepool}").split()
        return {n for n in names if n.startswith(PREFIX)}

    def launch(self, name, plan):
        self.kubectl("create", "-f", "-", input=json.dumps(objects(name, plan)))

    def look(self, name):
        """The NodeClaim and the Node of a NodePool, or None for each."""
        both = [json.loads(self.kubectl("get", what, "-l", "karpenter.sh/nodepool=" + name, "-o", "json", "--show-managed-fields"))["items"]
                for what in ("nodeclaims.karpenter.sh", "nodes")]
        return tuple(items[0] if items else None for items in both)

    def remove(self, name):
        self.kubectl("delete", "pod", name, "-n", "default", "--ignore-not-found", "--wait=false")
        self.kubectl("delete", "nodepools.karpenter.sh", name, "--ignore-not-found", "--wait=false")


class Results:
    """The file: one line when a plan is launched, one when it has ended."""

    def __init__(self, path):
        self.path, self.lines = path, []
        if os.path.exists(path):
            with open(path, encoding="utf-8") as f:
                for line in f:
                    try:
                        self.lines.append(json.loads(line))
                    except ValueError:
                        print(f"{path}: a line that is not whole is left out", file=sys.stderr)

    def add(self, **line):
        self.lines.append(line)
        # A line cut short by a crash must not swallow this one.
        with open(self.path, "a+b") as f:
            f.seek(0, os.SEEK_END)
            if f.tell():
                f.seek(-1, os.SEEK_END)
                if f.read(1) != b"\n":
                    f.write(b"\n")
            f.write(json.dumps(line).encode() + b"\n")
            f.flush()
            os.fsync(f.fileno())

    def last(self):
        """The last line of each plan."""
        return {line["plan"]: line for line in self.lines}

    def spent(self):
        return sum(line.get("cost", 0) for line in self.lines)

    def open(self):
        """Launches that have no end: whatever ran them was killed."""
        return [line for line in self.last().values() if line["status"] == "launched"]


class Survey:
    def __init__(self, world, results, region, choose, max_total, again=False, say=print):
        self.world, self.results, self.region, self.choose = world, results, region, choose
        self.max_total, self.again, self.say = max_total, again, say
        self.running, self.queue, self.stopped, self.failures = {}, [], None, 0
        self.interrupted = False

    # Money.

    def cost(self, item, until):
        return item["price"] * hours(until - item["launched"])

    def committed(self):
        """Spent already, and what the running nodes can still come to."""
        now = self.world.now()
        return self.results.spent() + sum(
            self.cost(i, max(now + REMOVE_LIMIT, i["launched"] + READY_LIMIT + REMOVE_LIMIT)) for i in self.running.values())

    # One plan.

    def launch(self, name):
        """Launch the plan, if it is to be had and the total allows it."""
        plans, stock = self.world.offers(self.region)
        plan = next((p for p in self.choose(plans) if p["id"] == name), None)
        if plan is None or name not in stock:
            self.end(name, "not tested", "out of stock" if plan else "no longer among the plans chosen, or its price has gone up")
            return
        price = survey.price(plan, self.region)
        worst = price * hours(READY_LIMIT + REMOVE_LIMIT)
        if self.committed() + worst > self.max_total + 1e-9:
            self.stop(f"{name} could bring the total to ${self.committed() + worst:.2f}, above the limit of ${self.max_total:.2f}")
            return
        item = {"plan": name, "price": price, "launched": self.world.now(), "pool": False, "removing": None, "result": None}
        self.running[name] = item
        self.results.add(plan=name, status="launched", price=price, at=item["launched"])
        self.say(f"{name}: launching, ${price:.3f} an hour")
        self.world.launch(PREFIX + name, plan)

    def step(self, item, pools):
        """Look after one running plan. `pools` is None if Vultr did not answer."""
        name, now = item["plan"], self.world.now()
        item["pool"] = item["pool"] or bool(pools and PREFIX + name in pools)
        if item["removing"] is None:
            self.watch(item, pools, now - item["launched"])
        if item["removing"] is not None:
            self.remove(item, pools)

    def watch(self, item, pools, age):
        try:
            claim, node = self.world.look(PREFIX + item["plan"])
        except ERRORS as err:
            self.say(f"{item['plan']}: could not look: {err}")
            claim = node = None
        if claim and node and is_true(claim, "Initialized") and is_true(node, "Ready"):
            item["result"], self.failures = ("measured", measure(claim, node)), 0
        elif not item["pool"] and pools is not None and age >= POOL_LIMIT:
            why = next((c.get("reason") for c in (claim or {}).get("status", {}).get("conditions") or [] if c.get("type") == "Launched"), None)
            item["result"] = ("not tested", {"why": f"no node pool was made in {POOL_LIMIT} seconds ({why or 'see the controller log'})"})
        elif age >= READY_LIMIT:
            item["result"] = ("never ready", {"why": f"not ready in {READY_LIMIT} seconds"})
            self.failures += 1
            if self.failures >= FAILURES:
                self.stop(f"{FAILURES} nodes in a row were never ready")
        if item["result"]:
            self.say(f"{item['plan']}: {item['result'][0]}, removing")
            item["removing"] = self.world.now()

    def remove(self, item, pools):
        """Ask for the node to go until neither Vultr nor the cluster has it."""
        name = PREFIX + item["plan"]
        try:
            self.world.remove(name)
            gone = pools is not None and name not in pools and name not in self.world.nodepools()
        except ERRORS as err:
            self.say(f"{item['plan']}: removing: {err}")
            gone = False
        if gone:
            self.finish(item)
        elif self.world.now() - item["removing"] >= REMOVE_LIMIT:
            self.stop(f"{item['plan']} does not go")

    def finish(self, item, left=False):
        status, more = item["result"] or ("interrupted", {})
        cost = self.cost(item, self.world.now()) if item["pool"] or left or status != "not tested" else 0
        del self.running[item["plan"]]
        self.end(item["plan"], status, cost=cost, price=item["price"], **more, **({"left": True} if left else {}))

    def end(self, name, status, why=None, cost=0, **more):
        self.results.add(plan=name, status=status, cost=cost, **({"why": why} if why else {}), **more)
        self.say(f"{name}: {status}{f' ({why})' if why else ''}, ${cost:.2f}; ${self.results.spent():.2f} in all")

    def interrupt(self, *_):
        """For a signal. It only leaves a note, which the loop reads: an
        exception could come in the middle of removing a node."""
        self.interrupted = True
        self.stop("interrupted; removing the nodes, which takes some minutes")

    def stop(self, why):
        if not self.stopped:
            self.stopped = why
            self.say(f"LAUNCHING NO MORE: {why}")

    # All of them.

    def pools(self):
        try:
            return self.world.pools()
        except ERRORS as err:
            self.say(f"Vultr did not list the node pools: {err}")
            return None

    def tidy(self):
        """Remove what an earlier run that was killed may have left, and
        count what it can have cost."""
        for line in self.results.open():
            self.running[line["plan"]] = {"plan": line["plan"], "price": line["price"], "launched": line["at"], "pool": True,
                                          "removing": self.world.now(), "result": None}
        for name in (self.pools() or set()) | self.world.nodepools():
            plan = name.removeprefix(PREFIX)
            if plan not in self.running:
                raise SystemExit(f"{name} is in the cluster and not in {self.results.path}. Remove it, or give the file of the run that made it.")
        self.drain()

    def drain(self):
        """Remove everything that runs. What does not go is recorded as left."""
        for item in self.running.values():
            item["removing"] = self.world.now()
        while self.running:
            pools = self.pools()
            for item in list(self.running.values()):
                self.step(item, pools)
                if item["plan"] in self.running and self.world.now() - item["removing"] >= REMOVE_LIMIT:
                    self.finish(item, left=True)
            if self.running:
                self.world.sleep(POLL)

    def nothing_left(self):
        """True only if both Vultr and the cluster say so."""
        for _ in range(4):
            try:
                left = self.world.pools() | self.world.nodepools()
            except ERRORS as err:
                left = {f"not known: {err}"}
            if not left:
                return True
            self.world.sleep(POLL)
        self.say("STILL THERE, AND MAY BILL BY THE HOUR: " + ", ".join(sorted(left)) + ". Run hack/e2e/down.sh now.")
        return False

    def run(self):
        """Survey the plans. Returns True if all have a measurement and
        nothing is left."""
        plans, _ = self.world.offers(self.region)
        chosen = [p["id"] for p in self.choose(plans)]
        clean = False
        try:
            self.tidy()
            last = self.results.last()
            if any(line.get("left") for line in last.values()) and not self.nothing_left():
                return False
            skip = ("measured",) if self.again else ("measured", "never ready", "interrupted")
            self.queue = [n for n in chosen if last.get(n, {}).get("status") not in skip]
            self.say(f"{len(self.queue)} of {len(chosen)} plans to do; ${self.results.spent():.2f} of ${self.max_total:.2f} spent")
            quiet = self.world.now()
            while not self.interrupted and (self.running or (self.queue and not self.stopped)):
                pools = self.pools() if self.running else set()
                for item in list(self.running.values()):
                    self.step(item, pools)
                while self.queue and len(self.running) < AT_ONCE and not self.stopped:
                    name = self.queue[0]
                    try:
                        self.launch(name)
                        quiet = self.world.now()
                    except ERRORS as err:
                        self.say(f"{name}: {err}")
                        if name not in self.running:  # prices or stock could not be read
                            if self.world.now() - quiet >= POOL_LIMIT:
                                self.stop("prices and stock cannot be read")
                            break
                    if not self.stopped:
                        self.queue.pop(0)
                if any(i["removing"] is not None and self.world.now() - i["removing"] >= REMOVE_LIMIT for i in self.running.values()) \
                        and all(i["removing"] is not None for i in self.running.values()):
                    break  # only nodes that do not go: the end below gives them one more chance
                self.world.sleep(POLL)
        finally:
            self.drain()
            clean = self.nothing_left()
        last = self.results.last()
        missing = [n for n in chosen if last.get(n, {}).get("status") != "measured"]
        if missing:
            self.say(f"{len(missing)} plan(s) without a measurement: {', '.join(missing)}")
        return clean and not missing


def differences(line):
    """What the provider got wrong about a node."""
    found = []
    for field in ("capacity", "allocatable"):
        for r in RESOURCES:
            guess, real = (record.quantity(line[side][field].get(r)) or 0 for side in ("predicted", "actual"))
            if guess > real:
                found.append(f"{field} {r}: expected {line['predicted'][field].get(r)}, has {line['actual'][field].get(r) or 'none'}")
            elif real and field == "allocatable" and guess < 0.9 * real:
                found.append(f"{field} {r}: expected only {line['predicted'][field].get(r) or 'none'} of {line['actual'][field].get(r)}")
    unset = not_vkes({name: origin for name, (_, origin) in line["labels"].items()})
    for name, (value, origin) in line["labels"].items():
        if name in unset:
            found.append(f"label {name}: VKE did not set it to {value}")
        elif origin not in ("vke", "karpenter"):
            found.append(f"label {name}: {origin}")
    return found


def report(results):
    last = sorted(results.last().values(), key=lambda line: (line.get("price") or 0, line["plan"]))
    for line in last:
        if line["status"] != "measured":
            print(f"{line['plan']:<30} {line['status'].upper()}{': ' + line['why'] if line.get('why') else ''}"
                  f"{'  NOT REMOVED' if line.get('left') else ''}")
            continue
        wrong = differences(line)
        print(f"{line['plan']:<30} registered {line['registered_s']} s, ready {line['ready_s']} s, ${line['cost']:.2f}"
              f"{'  NOT REMOVED' if line.get('left') else ''}{'' if wrong else '  as predicted'}")
        for difference in wrong:
            print(f"    {difference}")
    print(f"\n{sum(line['status'] == 'measured' for line in last)} measured of {len(last)}; at most ${results.spent():.2f} for the nodes,"
          " every started hour counted")


def chooser(args, region):
    families, names = survey.DEFAULT_FAMILIES.split(","), [n for n in args.plans.split(",") if n]

    def choose(plans):
        # Not --per-size again at each launch: a plan that a price change
        # makes second in its size is still one that was chosen.
        return [p for p in survey.choose(plans, region, families, names, False, args.max_hourly) if p["type"] in families]
    if not args.per_size:
        return choose
    first = {}

    def choose_once(plans):
        if not first:
            first.update({p["id"]: True for p in survey.choose(plans, region, families, names, True, args.max_hourly) if p["type"] in families})
        return [p for p in choose(plans) if p["id"] in first]
    return choose_once


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    commands = parser.add_subparsers(dest="command", required=True)
    run = commands.add_parser("run")
    run.add_argument("results")
    run.add_argument("--plans", default="")
    run.add_argument("--max-hourly", type=float)
    run.add_argument("--per-size", action="store_true")
    run.add_argument("--max-total", type=float, required=True)
    run.add_argument("--again", action="store_true")
    commands.add_parser("report").add_argument("results")
    commands.add_parser("labels").add_argument("nodepool")
    args = parser.parse_args(argv)
    if args.command == "report":
        report(Results(args.results))
        return 0
    if args.command == "labels":
        _, node = World("", "").look(args.nodepool)
        if node is None:
            sys.exit(f"{args.nodepool} has no node")
        origins = label_origins(node)
        for name, origin in origins.items():
            print(f"  {name}={(node['metadata'].get('labels') or {}).get(name)}  set by: {origin}")
        return 1 if not_vkes(origins) else 0
    if not args.plans and args.max_hourly is None:
        parser.error("say which plans: --plans or --max-hourly")
    key, cluster = os.environ.get("VULTR_API_KEY", "").strip(), os.environ.get("VKE_CLUSTER_ID", "").strip()
    if not key or not cluster or not os.environ.get("KUBECONFIG"):
        parser.error("KUBECONFIG, VKE_CLUSTER_ID and VULTR_API_KEY must be set")

    world, results = World(cluster, key), Results(args.results)
    region = world.region()
    it = Survey(world, results, region, chooser(args, region), args.max_total, args.again)
    signal.signal(signal.SIGINT, it.interrupt)
    signal.signal(signal.SIGTERM, it.interrupt)
    done = it.run()
    report(results)
    return 0 if done else 1


if __name__ == "__main__":
    sys.exit(main())
