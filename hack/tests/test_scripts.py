#!/usr/bin/env python3
"""Tests for the scripts in hack/, none of which can be tried for real
without a cluster that costs money. Run with `make test-scripts`."""
import importlib.machinery
import importlib.util
import io
import pathlib
import random
import unittest

HACK = pathlib.Path(__file__).resolve().parent.parent


def load(name, path):
    loader = importlib.machinery.SourceFileLoader(name, str(HACK / path))
    spec = importlib.util.spec_from_loader(name, loader)
    module = importlib.util.module_from_spec(spec)
    loader.exec_module(module)
    return module


cleanup = load("cleanup_account", "cleanup-account.py")
vke_version = load("vke_version", "vke-version.py")
pools = load("pools", "e2e/pools.py")
metrics = load("metrics", "e2e/metrics.py")
reboot = load("reboot_node", "e2e/reboot-node.py")
orphan = load("orphan_pool", "e2e/orphan-pool.py")


class FakeVultr:
    """The part of the Vultr API the cleanup script uses, with VKE's rule
    that neither a pending node pool nor its cluster can be deleted."""

    def __init__(self, clusters):
        # {cluster id: {"label": ..., "pools": {pool id: {"status": ..., "nodes": n}}}}
        self.clusters = clusters
        self.calls = []

    def _pools(self, cid):
        return [{"id": pid, "label": pid, "plan": "vc2-2c-4gb", "status": p["status"], "nodes": [{}] * p["nodes"]}
                for pid, p in self.clusters[cid]["pools"].items()]

    def call(self, method, path):
        self.calls.append((method, path))
        parts = path.split("?")[0].strip("/").split("/")
        if parts[:2] != ["kubernetes", "clusters"]:
            return 404, {"error": "not found"}
        if len(parts) == 2 and method == "GET":
            return 200, {"vke_clusters": [{"id": cid, "label": c["label"], "region": "ewr", "node_pools": self._pools(cid)}
                                          for cid, c in self.clusters.items()]}
        cid = parts[2]
        if cid not in self.clusters:
            return 404, {"error": "not found"}
        cluster = self.clusters[cid]
        if parts[3:] == ["node-pools"] and method == "GET":
            return 200, {"node_pools": self._pools(cid)}
        if parts[3:] == ["delete-with-linked-resources"] and method == "DELETE":
            if any(p["status"] != "active" for p in cluster["pools"].values()):
                return 409, {"error": "Cannot close until all node pools are active"}
            del self.clusters[cid]
            return 204, {}
        if len(parts) == 5 and parts[3] == "node-pools" and method == "DELETE":
            pool = cluster["pools"].get(parts[4])
            if pool is None:
                return 404, {"error": "not found"}
            if pool["status"] != "active":
                return 403, {"error": "Cannot close Node Pool until it is active."}
            del cluster["pools"][parts[4]]
            return 204, {}
        return 404, {"error": "not found"}

    def list(self, path, key):
        return self.call("GET", path)[1].get(key, [])


class CleanupAccount(unittest.TestCase):
    def test_blocked_cluster_loses_its_active_pools_and_keeps_the_pending_one(self):
        # What the account looked like on 2026-12-22.
        vultr = FakeVultr({"c1": {"label": "karpenter-test-e2e", "pools": {
            "system": {"status": "active", "nodes": 1},
            "fine": {"status": "active", "nodes": 1},
            "stuck": {"status": "pending", "nodes": 1},
        }}})
        said = []
        cleanup.unblock(vultr, "c1", said.append)
        self.assertEqual(set(vultr.clusters["c1"]["pools"]), {"stuck"})
        text = "\n".join(said)
        self.assertIn("IN THE WAY: node pool stuck", text)
        self.assertIn("deleted active node pool system", text)
        self.assertIn("deleted active node pool fine", text)

    def test_the_report_names_the_pool_in_the_way(self):
        vultr = FakeVultr({"c1": {"label": "karpenter-test-e2e", "pools": {"stuck": {"status": "pending", "nodes": 0}}}})
        said = []
        cleanup.report_left(vultr, cleanup.find(vultr, "karpenter-test", False), said.append)
        text = "\n".join(said)
        self.assertIn("GAVE UP with 1 item(s) left", text)
        self.assertIn("node pool stuck", text)
        self.assertIn("only Vultr\n      support can remove it", text)
        self.assertIn("should cost nothing", text)
        self.assertNotIn("may still be billing", text)

    def test_the_report_warns_when_nodes_are_left(self):
        vultr = FakeVultr({"c1": {"label": "karpenter-test-e2e", "pools": {"stuck": {"status": "pending", "nodes": 1}}}})
        said = []
        cleanup.report_left(vultr, cleanup.find(vultr, "karpenter-test", False), said.append)
        self.assertIn("may still be billing", "\n".join(said))

    def test_only_clusters_with_the_prefix_are_in_scope(self):
        vultr = FakeVultr({
            "c1": {"label": "karpenter-test-e2e", "pools": {}},
            "c2": {"label": "production", "pools": {}},
        })
        self.assertEqual([f[1] for f in cleanup.find(vultr, "karpenter-test", False)], ["c1"])

    def test_property_unblock_never_touches_another_cluster_or_a_pending_pool(self):
        rng = random.Random(18)
        for _ in range(300):
            clusters = {
                f"c{i}": {"label": "x", "pools": {
                    f"p{i}-{j}": {"status": rng.choice(["active", "pending", "pending", "weird"]), "nodes": rng.randint(0, 2)}
                    for j in range(rng.randint(0, 5))}}
                for i in range(rng.randint(1, 3))}
            vultr = FakeVultr(clusters)
            before = {cid: {pid: dict(p) for pid, p in c["pools"].items()} for cid, c in clusters.items()}
            cleanup.unblock(vultr, "c0", lambda line: None)
            for cid, was in before.items():
                left = vultr.clusters[cid]["pools"]
                if cid != "c0":
                    self.assertEqual(left, was)
                    continue
                self.assertEqual(set(left), {pid for pid, p in was.items() if p["status"] != "active"})
            for method, path in vultr.calls:
                self.assertTrue(path.startswith("/kubernetes/clusters/c0/"), path)


class VKEVersion(unittest.TestCase):
    OFFERED = ["v1.37.4+1", "v1.36.8+1", "v1.36.10+1", "v1.36.10+2", "v1.35.12+1"]

    def test_examples(self):
        pick = vke_version.pick
        self.assertEqual(pick(self.OFFERED), "v1.37.4+1")
        self.assertEqual(pick(self.OFFERED, "v1.36"), "v1.36.10+2")
        self.assertEqual(pick(self.OFFERED, "1.35"), "v1.35.12+1")
        self.assertEqual(pick(self.OFFERED, "v1.36.8+1"), "v1.36.8+1")
        self.assertIsNone(pick(self.OFFERED, "v1.36.9+1"))
        self.assertIsNone(pick(self.OFFERED, "v1.34"))
        self.assertIsNone(pick(self.OFFERED, "latest"))
        self.assertIsNone(pick([], ""))
        self.assertEqual(pick(["junk", "v1.36.8+1", ""], ""), "v1.36.8+1")

    def test_property_the_pick_is_offered_matches_and_is_the_newest(self):
        rng = random.Random(21)
        for _ in range(500):
            offered = [f"v1.{rng.randint(33, 38)}.{rng.randint(0, 15)}+{rng.randint(1, 3)}" for _ in range(rng.randint(0, 8))]
            minor = f"v1.{rng.randint(33, 38)}"
            got = vke_version.pick(offered, minor)
            matching = [v for v in offered if v.startswith(minor + ".")]
            if not matching:
                self.assertIsNone(got)
                continue
            self.assertIn(got, matching)
            for v in matching:
                self.assertLessEqual(vke_version.key(v), vke_version.key(got))


class Pools(unittest.TestCase):
    def test_describe_marks_what_is_in_the_way_and_skips_unmanaged_pools(self):
        managed = {"karpenter.ksroot.com/managed": "true", "karpenter.ksroot.com/nodeclaim": "nc-1",
                   "karpenter.ksroot.com/nodepool": "e2e-a"}
        lines = pools.describe([
            {"id": "a", "status": "active", "plan": "vc2-2c-4gb", "nodes": [{}], "labels": managed},
            {"id": "b", "status": "pending", "plan": "vc2-2c-4gb", "nodes": [], "labels": managed},
            {"id": "system", "status": "active", "plan": "vc2-2c-4gb", "nodes": [{}], "labels": {}},
        ])
        self.assertEqual(len(lines), 2)
        self.assertNotIn("not active", lines[0])
        self.assertIn("not active", lines[1])
        self.assertIn("nodeclaim=nc-1", lines[1])
        self.assertEqual(pools.describe([]), ["no Karpenter-managed node pools"])


class RebootNode(unittest.TestCase):
    def test_instance_id(self):
        self.assertEqual(reboot.instance_id("vultr://abc-123"), "abc-123")
        for bad in ("", "vultr://", "aws:///zone/i-1", "vultr://a/b", "vultr://a b"):
            self.assertIsNone(reboot.instance_id(bad))

    def test_came_back_needs_a_new_boot_id_and_ready(self):
        def node(boot_id, ready):
            return {"status": {"nodeInfo": {"bootID": boot_id},
                               "conditions": [{"type": "Ready", "status": "True" if ready else "False"}]}}
        self.assertFalse(reboot.came_back("one", node("one", True)))   # not rebooted yet
        self.assertFalse(reboot.came_back("one", node("two", False)))  # rebooted, not Ready
        self.assertFalse(reboot.came_back("one", node("", True)))
        self.assertFalse(reboot.came_back("one", {}))
        self.assertTrue(reboot.came_back("one", node("two", True)))


class OrphanPool(unittest.TestCase):
    def test_the_pool_looks_like_one_of_the_providers_and_takes_no_pods(self):
        pool = orphan.body("uid-1")
        self.assertEqual((pool["node_quantity"], pool["min_nodes"], pool["max_nodes"], pool["auto_scaler"]), (1, 1, 1, False))
        self.assertEqual(pool["labels"]["karpenter.ksroot.com/managed"], "true")
        self.assertEqual(pool["labels"]["karpenter.ksroot.com/nodeclaim-uid"], "uid-1")
        self.assertEqual(pool["taints"][0]["effect"], "NoSchedule")
        # What the provider's own garbage collection looks for.
        self.assertEqual(pools.describe([dict(pool, id="p", status="pending", nodes=[])])[0].split()[0], "p")

    def test_delete_only_ever_picks_the_tests_own_pools(self):
        managed = "karpenter.ksroot.com/managed"
        nodepool = "karpenter.ksroot.com/nodepool"
        self.assertEqual(orphan.mine([
            {"id": "ours", "labels": {managed: "true", nodepool: "e2e-orphan"}},
            {"id": "another-test", "labels": {managed: "true", nodepool: "e2e-baseline"}},
            {"id": "unmanaged-lookalike", "labels": {nodepool: "e2e-orphan"}},
            {"id": "system", "labels": None},
        ]), ["ours"])


PAGE = """# HELP karpenter_vultr_api_requests_total Requests.
# TYPE karpenter_vultr_api_requests_total counter
karpenter_vultr_api_requests_total{operation="list_node_pools",status="200"} %d
karpenter_vultr_api_requests_total{operation="get_node_pool",status="502"} %d
karpenter_vultr_api_retries_total{operation="get_node_pool"} %d
karpenter_vultr_node_pools{status="pending"} 1
karpenter_vultr_api_request_duration_seconds_bucket{operation="list_node_pools",le="0.5"} %d
karpenter_vultr_api_request_duration_seconds_bucket{operation="list_node_pools",le="+Inf"} %d
"""


class Metrics(unittest.TestCase):
    def test_report_shows_the_change_and_flags_server_errors(self):
        before = metrics.parse(PAGE % (10, 0, 0, 10, 10))
        after = metrics.parse(PAGE % (25, 1, 1, 24, 25))
        changed = metrics.delta(after, before)
        self.assertEqual(metrics.total(changed, "karpenter_vultr_api_requests_total"), 16)
        self.assertEqual(metrics.quantile(changed, "karpenter_vultr_api_request_duration_seconds", 0.5,
                                          operation="list_node_pools"), 0.5)
        out = io.StringIO()
        problems = metrics.report(after, changed, out)
        self.assertEqual(problems, ["1 get_node_pool request(s) ended with status 502"])
        self.assertIn("list_node_pools", out.getvalue())
        self.assertIn("pending: 1", out.getvalue())

    def test_a_clean_run_has_no_problems(self):
        samples = metrics.parse(PAGE % (5, 0, 0, 5, 5))
        self.assertEqual(metrics.report(samples, samples, io.StringIO()), [])

    def test_a_restarted_controller_is_taken_whole(self):
        before = metrics.parse(PAGE % (100, 0, 0, 100, 100))
        after = metrics.parse(PAGE % (3, 0, 0, 3, 3))
        self.assertEqual(metrics.total(metrics.delta(after, before), "karpenter_vultr_api_requests_total"), 3)


if __name__ == "__main__":
    unittest.main()
