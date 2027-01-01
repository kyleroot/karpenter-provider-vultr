#!/usr/bin/env python3
"""Tests for the scripts in hack/, none of which can be tried for real
without a cluster that costs money. Run with `make test-scripts`."""
import datetime
import importlib.machinery
import importlib.util
import contextlib
import io
import json
import os
import pathlib
import random
import re
import shutil
import subprocess
import sys
import tempfile
import unittest
from unittest import mock
import urllib.error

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
sys.path.insert(0, str(HACK / "e2e"))
alter = load("alter_pool", "e2e/alter-pool.py")
orphan = load("orphan_pool", "e2e/orphan-pool.py")
record = load("record", "e2e/record.py")
image = load("image_exists", "e2e/image-exists.py")
survey = load("survey", "e2e/survey.py")
upgrade = load("upgrade", "e2e/upgrade.py")
survey_run = load("survey_run", "e2e/survey-run.py")
alerts = load("alerts_check", "alerts-check.py")


class FakeVultr:
    """The part of the Vultr API the cleanup script uses, with VKE's rule
    that neither a pending node pool nor its cluster can be deleted."""

    def __init__(self, clusters):
        # {cluster id: {"label": ..., "pools": {pool id: {"status": ..., "nodes": n}}}}
        self.clusters = clusters
        self.calls = []
        self.vpcs = {}  # {id: description}
        self.refused_vpcs = set()
        self.gateways = {}  # {VPC id: {gateway id}}
        self.vanished = set()  # VPCs still listed that are gone

    def _pools(self, cid):
        return [{"id": pid, "label": pid, "plan": "vc2-2c-4gb", "status": p["status"],
                 "nodes": [{"id": f"{pid}-node{i}", "status": p["status"]} for i in range(p["nodes"])]}
                for pid, p in self.clusters[cid]["pools"].items()]

    def call(self, method, path):
        self.calls.append((method, path))
        parts = path.split("?")[0].strip("/").split("/")
        if parts == ["vpcs"] and method == "GET":
            return 200, {"vpcs": [{"id": i, "description": d} for i, d in self.vpcs.items()]}
        if parts == ["account"]:
            return 200, {"account": {"email": "test@example.com"}}
        if parts[0] == "vpcs" and parts[2:3] == ["nat-gateway"]:
            if parts[1] not in self.vpcs or parts[1] in self.vanished:
                return 404, {"error": "not found"}
            there = self.gateways.get(parts[1], set())
            if method == "GET":
                return 200, {"nat_gateways": [{"id": g, "label": "gw"} for g in sorted(there)]}
            if parts[3] not in there:
                return 404, {"error": "not found"}
            there.remove(parts[3])
            return 204, {}
        if parts[0] == "vpcs" and method == "DELETE":
            if parts[1] in self.refused_vpcs or self.gateways.get(parts[1]):
                return 409, {"error": "in use"}
            return (204, {}) if self.vpcs.pop(parts[1], None) is not None else (404, {"error": "not found"})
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
            if any(p["status"] != "active" or p.get("refuses") for p in cluster["pools"].values()):
                return 409, {"error": "Cannot close until all node pools are active"}
            del self.clusters[cid]
            return 204, {}
        if len(parts) == 5 and parts[3] == "node-pools" and method == "DELETE":
            pool = cluster["pools"].get(parts[4])
            if pool is None:
                return 404, {"error": "not found"}
            if pool["status"] != "active":
                return 403, {"error": "Cannot close Node Pool until it is active."}
            if pool.get("refuses"):
                return 403, {"error": "Cannot close Node Pool until all nodes are active."}
            del cluster["pools"][parts[4]]
            return 204, {}
        return 404, {"error": "not found"}

    list = cleanup.Vultr.list


class FakeTime:
    """A clock that only sleeping moves."""

    def __init__(self):
        self.now = 0

    def time(self):
        return self.now

    def sleep(self, seconds):
        self.now += seconds


class CleanupRun(unittest.TestCase):
    """The whole of cleanup-account.py, on a clock that does not wait."""

    def run_main(self, vultr, *args):
        out, clock = io.StringIO(), FakeTime()
        with mock.patch.object(cleanup, "Vultr", lambda key: vultr), mock.patch.object(cleanup, "time", clock), \
                mock.patch.dict(os.environ, {"VULTR_API_KEY": "fake"}), \
                mock.patch("sys.argv", ["cleanup-account.py", *args]), \
                contextlib.redirect_stdout(out), contextlib.redirect_stderr(out):
            try:
                status = cleanup.main()
            except SystemExit as stop:
                out.write(str(stop.code))
                status = stop.code if isinstance(stop.code, int) else 1
        return status, out.getvalue(), clock.now

    def test_a_pool_that_never_becomes_active(self):
        vultr = FakeVultr({"c1": {"label": "karpenter-test-e2e", "pools": {
            "system": {"status": "active", "nodes": 1}, "stuck": {"status": "pending", "nodes": 1}}}})
        status, text, took = self.run_main(vultr, "--delete", "--wait", "600")
        self.assertEqual(status, 1)
        self.assertTrue(600 < took <= 630, took)
        self.assertEqual(set(vultr.clusters["c1"]["pools"]), {"stuck"})
        left = text.split("GAVE UP")[1]
        self.assertIn("HTTP 409: Cannot close until all node pools are active", left)
        self.assertIn("node pool stuck (stuck, vc2-2c-4gb): pending, 1 node(s): stuck-node0 pending", left)
        self.assertNotIn("node pool system", left)

    def test_an_active_pool_that_refuses_deletion(self):
        vultr = FakeVultr({"c1": {"label": "karpenter-test-e2e", "pools": {"p": {"status": "active", "nodes": 1, "refuses": True}}}})
        status, text, _ = self.run_main(vultr, "--delete", "--wait", "60")
        self.assertEqual(status, 1)
        left = text.split("GAVE UP")[1]
        self.assertIn("HTTP 403: Cannot close Node Pool until all nodes are active", left)
        self.assertIn("refuses to delete a node pool that it reports as active", left)
        self.assertIn("may still be billing", left)

    def test_a_pool_that_becomes_active_in_time_is_waited_for(self):
        vultr = FakeVultr({"c1": {"label": "karpenter-test-e2e", "pools": {"slow": {"status": "pending", "nodes": 1}}}})
        ask, asked = vultr.call, []

        def call(method, path):
            asked.append(path)
            if len(asked) == 12:
                vultr.clusters["c1"]["pools"]["slow"]["status"] = "active"
            return ask(method, path)
        vultr.call = call
        status, text, _ = self.run_main(vultr, "--delete")
        self.assertEqual((status, vultr.clusters), (0, {}))
        self.assertIn("Clean", text)

    def test_what_else_the_account_holds_is_listed_and_not_touched(self):
        vultr = FakeVultr({"c1": {"label": "karpenter-test-e2e", "pools": {"stuck": {"status": "pending", "nodes": 0}}}})
        inner = vultr.list
        vultr.list = lambda path, key: [{"id": "vol-1", "label": "pvc-1", "size_gb": 10}] if key == "blocks" else inner(path, key)
        _, text, _ = self.run_main(vultr, "--delete", "--wait", "0")
        self.assertIn("vol-1  pvc-1 10 GB", text)
        self.assertFalse([c for c in vultr.calls if c[0] == "DELETE" and "clusters" not in c[1]])

    def test_an_api_that_stops_answering_still_ends_in_a_report(self):
        vultr = FakeVultr({"c1": {"label": "karpenter-test-e2e", "pools": {"stuck": {"status": "pending", "nodes": 1}}}})
        inner, lists = vultr.list, []

        def flaky(path, key):
            lists.append(path)
            if len(lists) > 2:  # the clusters and the networks, once
                raise cleanup.APIError("listing " + path + ": no answer: timed out")
            return inner(path, key)
        vultr.list = flaky
        status, text, _ = self.run_main(vultr, "--delete", "--wait", "60")
        self.assertEqual(status, 1)
        self.assertIn("could not be listed at the end", text)
        self.assertIn("GAVE UP with 1 item(s) left", text)
        self.assertIn("NOT KNOWN: listing /instances", text)
        # And when it never answers, that is not taken for an empty account.
        status, text, _ = self.run_main(vultr)
        self.assertEqual(status, 1)
        self.assertIn("NOT KNOWN", text)

    def test_listing_names_the_node_pools_and_deletes_nothing(self):
        vultr = FakeVultr({"c1": {"label": "karpenter-test-e2e", "pools": {"stuck": {"status": "pending", "nodes": 1}}}})
        status, text, _ = self.run_main(vultr)
        self.assertEqual(status, 1)
        self.assertIn("node pool stuck", text)
        self.assertEqual({method for method, _ in vultr.calls}, {"GET"})

    def test_property_it_ends_in_time_and_names_everything_that_is_left(self):
        rng = random.Random(1812)
        for _ in range(200):
            vultr = FakeVultr({f"c{i}": {"label": "karpenter-test-e2e", "pools": {
                f"p{i}-{j}": {"status": rng.choice(["active", "active", "pending", "weird"]), "nodes": rng.randint(0, 2),
                              "refuses": rng.random() < 0.2}
                for j in range(rng.randint(0, 4))}} for i in range(rng.randint(1, 3))})
            wait = rng.randint(0, 900)
            status, text, took = self.run_main(vultr, "--delete", "--wait", str(wait))
            self.assertLessEqual(took, wait + 30)
            self.assertEqual(status, 1 if vultr.clusters else 0)
            left = text.split("GAVE UP")[-1]
            for cid, cluster in vultr.clusters.items():
                self.assertIn(cid, left)
                for pid in cluster["pools"]:
                    self.assertIn(f"node pool {pid} ", left)

    def test_a_lost_connection_is_an_answer_of_its_own(self):
        with mock.patch.object(cleanup, "time", FakeTime()), \
                mock.patch.object(cleanup.urllib.request, "urlopen", side_effect=TimeoutError("timed out")) as opened:
            self.assertEqual(cleanup.Vultr("fake").call("GET", "/x"), (0, {"error": "timed out"}))
            self.assertEqual(opened.call_count, 2)
            with self.assertRaises(cleanup.APIError):
                cleanup.Vultr("fake").list("/x", "x")


def cluster_id(n):
    return f"{n:08x}-0000-4000-8000-{n:012x}"


class ClusterNetwork(unittest.TestCase):
    """--network-of removes the network of the one cluster that was torn
    down, and never another."""

    run_main = CleanupRun.run_main

    def test_the_network_goes_after_its_cluster(self):
        mine, other = cluster_id(1), cluster_id(2)
        vultr = FakeVultr({mine: {"label": "karpenter-test-e2e", "pools": {}}, other: {"label": "production", "pools": {}}})
        vultr.vpcs = {"net-1": "VKE-Network-" + mine, "net-2": "VKE-Network-" + other, "net-3": "office"}
        status, text, _ = self.run_main(vultr, "--delete", "--network-of", mine)
        self.assertEqual(status, 0, text)
        self.assertEqual(set(vultr.vpcs), {"net-2", "net-3"})
        order = [c for c in vultr.calls if c[0] == "DELETE"]
        self.assertEqual(order, [("DELETE", f"/kubernetes/clusters/{mine}/delete-with-linked-resources"), ("DELETE", "/vpcs/net-1")])

    def test_the_network_of_a_cluster_that_cannot_be_deleted_stays(self):
        stuck = cluster_id(1)
        for label in ("karpenter-test-e2e", "another-name"):
            vultr = FakeVultr({stuck: {"label": label, "pools": {"p": {"status": "pending", "nodes": 0}}}})
            vultr.vpcs = {"net-1": "VKE-Network-" + stuck}
            self.run_main(vultr, "--delete", "--network-of", stuck, "--wait", "60")
            self.assertEqual(vultr.vpcs, {"net-1": "VKE-Network-" + stuck})
            self.assertNotIn(("DELETE", "/vpcs/net-1"), vultr.calls)

    def test_a_network_that_vultr_keeps_is_named(self):
        vultr = FakeVultr({})
        vultr.vpcs, vultr.refused_vpcs = {"net-1": "VKE-Network-" + cluster_id(1)}, {"net-1"}
        status, text, _ = self.run_main(vultr, "--delete", "--network-of", cluster_id(1), "--wait", "60")
        self.assertEqual(status, 1)
        self.assertIn("VKE-Network-" + cluster_id(1), text)
        self.assertIn("HTTP 409: in use", text)

    def test_only_a_whole_id_is_accepted(self):
        for bad in ("", "VKE", cluster_id(1)[:-1], cluster_id(1) + "0", ".*", cluster_id(1).replace("0", "?")):
            vultr = FakeVultr({})
            vultr.vpcs = {"net-1": "VKE-Network-" + bad}
            status, _, _ = self.run_main(vultr, "--delete", "--network-of", bad)
            self.assertEqual(status, 2)
            self.assertEqual(vultr.calls, [])

    def test_property_only_the_exact_network_of_a_gone_cluster_goes(self):
        rng = random.Random(52)
        for _ in range(300):
            ids = [cluster_id(n) for n in range(4)]
            there = {i: {"label": rng.choice(["karpenter-test-e2e", "production"]),
                         "pools": {"p": {"status": rng.choice(["active", "pending"]), "nodes": 1}}} for i in ids if rng.random() < 0.6}
            target = rng.choice(ids)
            names = ["VKE-Network-" + i for i in ids] + ["VKE-Network-" + target + "-2", "vke-network-" + target, "x VKE-Network-" + target, target, ""]
            vultr = FakeVultr(there)
            vultr.vpcs = before = {f"net-{k}": rng.choice(names) for k in range(6)}
            before = dict(before)
            delete = rng.random() < 0.8
            self.run_main(vultr, *(["--delete"] if delete else []), "--network-of", target, "--wait", "45")
            gone = {v for k, v in before.items() if k not in vultr.vpcs}
            if not delete or target in vultr.clusters:
                self.assertEqual(vultr.vpcs, before)
            else:
                self.assertLessEqual(gone, {"VKE-Network-" + target})
                self.assertNotIn("VKE-Network-" + target, vultr.vpcs.values())


class TestNetwork(unittest.TestCase):
    """The network and NAT Gateway that hack/test-cluster makes for private
    nodes: they bill, and go once their cluster has gone."""

    run_main = CleanupRun.run_main

    def test_they_go_after_the_cluster_and_the_gateway_first(self):
        vultr = FakeVultr({"c1": {"label": "karpenter-test-e2e", "pools": {}}})
        vultr.vpcs = {"net-1": "karpenter-test-e2e", "net-2": "office"}
        vultr.gateways = {"net-1": {"gw-1"}, "net-2": {"gw-2"}}
        status, text, _ = self.run_main(vultr)
        self.assertEqual(status, 1)
        self.assertIn("gw-1", text)
        self.assertNotIn("gw-2", text)
        self.assertFalse([c for c in vultr.calls if c[0] == "DELETE"])
        status, text, _ = self.run_main(vultr, "--delete")
        self.assertEqual(status, 0, text)
        self.assertEqual([c[1] for c in vultr.calls if c[0] == "DELETE"],
                         ["/kubernetes/clusters/c1/delete-with-linked-resources", "/vpcs/net-1/nat-gateway/gw-1", "/vpcs/net-1"])
        self.assertEqual((vultr.vpcs, vultr.gateways["net-2"]), ({"net-2": "office"}, {"gw-2"}))

    def test_a_cluster_that_cannot_be_deleted_keeps_them_and_they_are_named(self):
        vultr = FakeVultr({"c1": {"label": "karpenter-test-e2e", "pools": {"p": {"status": "pending", "nodes": 0}}}})
        vultr.vpcs, vultr.gateways = {"net-1": "karpenter-test-e2e"}, {"net-1": {"gw-1"}}
        status, text, _ = self.run_main(vultr, "--delete", "--wait", "60")
        self.assertEqual(status, 1)
        self.assertEqual((list(vultr.vpcs), vultr.gateways), (["net-1"], {"net-1": {"gw-1"}}))
        self.assertIn("gw-1", text.split("GAVE UP")[1])

    def test_another_cluster_that_is_stuck_does_not_keep_them(self):
        vultr = FakeVultr({"c1": {"label": "karpenter-test-old", "pools": {"p": {"status": "pending", "nodes": 0}}}})
        vultr.vpcs, vultr.gateways = {"net-1": "karpenter-test-new"}, {"net-1": {"gw-1"}}
        self.run_main(vultr, "--delete", "--wait", "60")
        self.assertEqual((vultr.vpcs, vultr.gateways), ({}, {"net-1": set()}))

    def test_everything_has_the_gateways_too_and_waits_for_the_cluster(self):
        for status, gone in (("active", True), ("pending", False)):
            vultr = FakeVultr({"c1": {"label": "mine", "pools": {"p": {"status": status, "nodes": 0}}}})
            vultr.vpcs = {"net-1": "mine", "net-2": "office"}
            vultr.gateways = {"net-1": {"gw-1"}, "net-2": {"gw-2"}}
            inner = vultr.list
            vultr.list = lambda path, key: [] if key in ("instances", "load_balancers", "blocks") else inner(path, key)
            with mock.patch.dict(os.environ, {"VULTR_TEST_ACCOUNT_EMAIL": "test@example.com"}):
                _, text, _ = self.run_main(vultr, "--everything", "--delete", "--wait", "60")
            self.assertIn("gw-1", text)
            self.assertEqual(vultr.vpcs, {} if gone else {"net-1": "mine"})
            self.assertEqual(vultr.gateways["net-1"], set() if gone else {"gw-1"})
            self.assertEqual(vultr.gateways["net-2"], set())

    def test_a_network_that_vanishes_while_it_is_looked_at_is_no_error(self):
        vultr = FakeVultr({})
        vultr.vpcs, vultr.vanished = {"net-1": "karpenter-test-e2e"}, {"net-1"}
        status, text, _ = self.run_main(vultr, "--delete")
        self.assertEqual(status, 0, text)

    def test_the_rest_of_the_account_includes_its_gateways(self):
        vultr = FakeVultr({"c1": {"label": "karpenter-test-e2e", "pools": {"p": {"status": "pending", "nodes": 0}}}})
        vultr.vpcs, vultr.gateways = {"net-1": "office"}, {"net-1": {"gw-1"}}
        _, text, _ = self.run_main(vultr, "--delete", "--wait", "0")
        self.assertIn("gw-1", text.split("also holds")[1])
        self.assertEqual(vultr.gateways, {"net-1": {"gw-1"}})

    def test_property_only_networks_with_the_prefix_go_and_never_before_their_cluster(self):
        rng = random.Random(81)
        for _ in range(300):
            labels = ["karpenter-test-a", "karpenter-test-b", "karpenter-live", "x karpenter-test-a", "office", ""]
            vultr = FakeVultr({f"c{i}": {"label": rng.choice(labels), "pools": {"p": {"status": rng.choice(["active", "active", "pending"]), "nodes": 1}}}
                               for i in range(rng.randint(0, 3))})
            vultr.vpcs = {f"net-{i}": rng.choice(labels) for i in range(rng.randint(0, 5))}
            vultr.gateways = {v: {f"gw-{v}"} for v in vultr.vpcs if rng.random() < 0.6}
            vpcs, gateways = dict(vultr.vpcs), {v: set(g) for v, g in vultr.gateways.items()}
            self.run_main(vultr, "--delete", "--wait", "60")
            left = {c["label"] for c in vultr.clusters.values()}
            for v, description in vpcs.items():
                if description.startswith("karpenter-test") and description not in left:
                    self.assertNotIn(v, vultr.vpcs)
                    self.assertFalse(vultr.gateways.get(v))
                else:
                    self.assertIn(v, vultr.vpcs)
                    self.assertEqual(vultr.gateways.get(v), gateways.get(v))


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
    SHARED = {"karpenter.ksroot.com/managed": "shared", "karpenter.ksroot.com/pool-key": "k"}
    OWNERS = {"n1": ("e2e-a", "nc-1"), "n2": ("e2e-b", "nc-2")}

    @classmethod
    def pool(cls, pid, *nodes, labels=None, **more):
        return {"id": pid, "status": "active", "plan": "vc2-2c-4gb", "node_quantity": len(nodes),
                "nodes": [{"id": n, "status": "active"} for n in nodes], "labels": cls.SHARED if labels is None else labels, **more}

    def test_describe_marks_what_is_in_the_way_and_skips_unmanaged_pools(self):
        found = [self.pool("a", "n1", "n3"), self.pool("b", status="pending", labels={"karpenter.ksroot.com/managed": "true"}),
                 self.pool("system", "n9", labels={})]
        lines = pools.describe(found, self.OWNERS)
        self.assertEqual(len(lines), 4)
        self.assertNotIn("not active", lines[0])
        self.assertIn("nodepool=e2e-a nodeclaim=nc-1", lines[1])
        self.assertIn("no nodeclaim", lines[2])
        self.assertIn("not active", lines[3])
        self.assertIn("(not known)", pools.describe(found, None)[1])
        self.assertEqual(pools.describe([], {}), ["no Karpenter-managed node pools"])

    def test_the_nodeclaims_say_whose_a_node_is(self):
        answer = {"items": [
            {"metadata": {"name": "nc-1", "labels": {"karpenter.sh/nodepool": "e2e-a"}}, "status": {"providerID": "vultr://n1"}},
            {"metadata": {"name": "launching", "labels": {"karpenter.sh/nodepool": "e2e-a"}}}]}
        with mock.patch.object(pools.subprocess, "run", return_value=mock.Mock(stdout=json.dumps(answer))):
            self.assertEqual(pools.claims(), {"n1": ("e2e-a", "nc-1")})

    def run_main(self, found, owners, *args):
        """Run the script against a list of listings, the last one repeated."""
        out, clock, left = io.StringIO(), FakeTime(), list(found)

        def ask(cluster, key):
            got = left.pop(0) if len(left) > 1 else left[0]
            if isinstance(got, Exception):
                raise got
            return got
        with mock.patch.object(pools, "pools", ask), mock.patch.object(pools, "claims", lambda: owners), mock.patch.object(pools, "time", clock), \
                mock.patch.dict(os.environ, {"VULTR_API_KEY": "fake", "VKE_CLUSTER_ID": "c"}), mock.patch("sys.argv", ["pools.py", *args]), \
                contextlib.redirect_stdout(out), contextlib.redirect_stderr(out):
            return pools.main(), out.getvalue(), clock.now

    def test_nodes_are_counted_by_nodepool_in_shared_pools(self):
        both = [self.pool("a", "n1", "n2", tag="t")]
        for args, want in (
            (("--nodepool", "e2e-a", "--expect", "1"), 0),
            (("--nodepool", "e2e-a", "--expect", "1", "--in-pools", "1"), 0),
            (("--nodepool", "e2e-a", "--expect", "1", "--in-pools", "2"), 1),
            (("--nodepool", "e2e-a", "--expect", "1", "--tag", "t"), 0),
            (("--nodepool", "e2e-a", "--expect", "1", "--tag", "other"), 1),
            (("--nodepool", "e2e-c", "--expect", "0"), 0),
            (("--nodepool", "e2e-a", "--expect", "0", "--wait", "0"), 1),
        ):
            self.assertEqual(self.run_main([both], self.OWNERS, *args)[0], want, args)

    def test_a_node_nobody_has_is_waited_for(self):
        left, clean = [self.pool("a", "n1", "n3")], [self.pool("a", "n1")]
        args = ("--nodepool", "e2e-a", "--expect", "1")
        status, _, took = self.run_main([left, OSError("no answer"), left, clean], self.OWNERS, *args)
        self.assertEqual((status, took), (0, 45))
        status, text, _ = self.run_main([left], self.OWNERS, *args)
        self.assertEqual(status, 1)
        self.assertIn("node n3 of node pool a", text)
        # Looking once, it is only named, unless nothing is expected.
        status, text, _ = self.run_main([left], self.OWNERS, *args, "--wait", "0")
        self.assertEqual(status, 0)
        self.assertIn("node n3", text)
        self.assertEqual(self.run_main([left], self.OWNERS, "--nodepool", "e2e-c", "--expect", "0", "--wait", "0")[0], 1)
        # So is a pool with no node.
        self.assertEqual(self.run_main([[self.pool("a", "n1"), self.pool("b")]], self.OWNERS, *args)[0], 1)

    def test_the_orphan_pool_is_counted_by_its_key_and_disturbs_nobody(self):
        found = [dict(orphan.body(), id="o", status="active", nodes=[{"id": "n8"}]), self.pool("a", "n1")]
        self.assertEqual(self.run_main([found], self.OWNERS, "--nodepool", "e2e-a", "--expect", "1")[0], 0)
        self.assertEqual(self.run_main([found], self.OWNERS, "--pool-key", orphan.KEY, "--expect", "1")[0], 0)
        self.assertEqual(self.run_main([found[1:]], self.OWNERS, "--pool-key", orphan.KEY, "--expect", "0")[0], 0)

    def test_only_a_pool_of_the_nodepool_alone_is_altered(self):
        alone, shared = self.pool("a", "n1"), self.pool("a", "n1", "n2")
        self.assertEqual(alter.pick([alone, self.pool("b", "n2")], self.OWNERS, "e2e-a")["id"], "a")
        for found in ([shared], [], [self.pool("a", "n1", "n3")], [self.pool("a", "n1", labels={})]):
            with self.assertRaises(SystemExit):
                alter.pick(found, self.OWNERS, "e2e-a")

    def wait_active(self, answers, wait=900):
        """Run the wait against a list of answers, the last one repeated."""
        out, clock, left = io.StringIO(), FakeTime(), list(answers)

        def ask(cluster, key):
            got = left.pop(0) if len(left) > 1 else left[0]
            if isinstance(got, Exception):
                raise got
            return got
        with mock.patch.object(pools, "pools", ask), mock.patch.object(pools, "time", clock), \
                contextlib.redirect_stdout(out), contextlib.redirect_stderr(out):
            return pools.wait_active("c", "fake", wait), out.getvalue(), clock.now

    def test_wait_active(self):
        ready = {"id": "a", "label": "system", "status": "active", "plan": "vc2-2c-4gb", "nodes": [{}]}
        pending = dict(ready, id="b", status="pending")
        self.assertEqual(self.wait_active([[ready]])[0], 0)
        self.assertEqual(self.wait_active([[], OSError("timed out"), [pending], [ready]])[0], 0)
        status, text, took = self.wait_active([[ready, pending]])
        self.assertEqual(status, 1)
        self.assertTrue(900 < took <= 915, took)
        self.assertIn("node pool b (system, vc2-2c-4gb): pending", text)
        self.assertNotIn("node pool a", text)
        # Neither silence nor an empty list is taken for success.
        self.assertIn("could not be listed: timed out", self.wait_active([OSError("timed out")])[1])
        self.assertEqual(self.wait_active([[]])[0], 1)

    def test_property_wait_active_succeeds_only_if_every_pool_is_ready(self):
        rng = random.Random(20)
        for _ in range(300):
            found = [{"id": f"p{i}", "status": rng.choice(["active", "active", "pending", "weird"]), "nodes": [{}] * rng.randint(0, 2)}
                     for i in range(rng.randint(0, 5))]
            bad = [p["id"] for p in found if p["status"] != "active" or not p["nodes"]]
            wait = rng.randint(0, 900)
            status, text, took = self.wait_active([found], wait)
            self.assertEqual(status, 0 if found and not bad else 1)
            self.assertLessEqual(took, wait + 15)
            for pid in bad:
                self.assertIn(f"node pool {pid} ", text)


class Shell(unittest.TestCase):
    """up.sh and down.sh, in a copy of the tree where every command that
    would reach Vultr or a cluster is a stand-in."""

    # The stand-ins write their arguments to $CALLS. HANG makes terraform's
    # `apply` or `destroy` run until it is interrupted.
    TERRAFORM = """echo "terraform $*" >>"$CALLS"
case " $* " in
  *" outbound_address "*) echo 192.0.2.7; exit 0 ;;
  *" nat_gateway_monthly "*) echo 12; exit 0 ;;
  *" output "*) echo "${CLUSTER_ID-cluster-1}"; exit 0 ;;
  *" state list "*) echo "${OLD_CLUSTER:-}"; exit 0 ;;
  *" $HANG "*) trap 'echo interrupted >>"$CALLS"; exit 1' INT; while :; do sleep 0.1; done ;;
  *" destroy "*) rm -f "$KUBECONFIG"; exit "${DESTROY_STATUS:-0}" ;;
  *" apply "*) exit "${APPLY_STATUS:-0}" ;;
esac
"""
    KUBECTL = """echo "kubectl $*" >>"$CALLS"
case " $* " in
  *" get vultrnodeclass e2e "*) echo ord ;;
  *" get nodes "*) [ -z "${NO_NODES:-}" ] && echo node-1 ;;
  *" get crd "*) [ -z "${NO_CRD:-}" ] && echo crd ;;
  *" get nodeclaims.karpenter.sh "*) [ -n "${CLAIMS_FAIL:-}" ] && exit 1; [ -z "${CLAIM:-}" ] || echo "$CLAIM" ;;
  *" get pv "*) [ -n "${VOLUMES_FAIL:-}" ] && exit 1; [ -z "${VOLUME:-}" ] || echo "$VOLUME" ;;
  *" get services -n default "*) [ -z "${BALANCER:-}" ] || echo "$BALANCER" ;;
  *" apply -f - "*) cat >/dev/null ;;
  *" apply -f test/"*) exit "${KUBECTL_APPLY_STATUS:-0}" ;;
esac
exit 0
"""

    def setUp(self):
        self.dir = pathlib.Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, self.dir)
        self.state = self.dir / "state"
        self.state.mkdir()
        for name in ("up.sh", "down.sh", "gpu.sh", "overlay.sh", "survey.sh", "suite.sh"):
            self.write(f"hack/e2e/{name}", (HACK / "e2e" / name).read_text())
        self.write("bin/terraform", "#!/usr/bin/env bash\n" + self.TERRAFORM)
        self.write("bin/kubectl", "#!/usr/bin/env bash\n" + self.KUBECTL)
        self.write("bin/helm", '#!/usr/bin/env bash\necho "helm $*" >>"$CALLS"\n')
        self.write("bin/git", "#!/usr/bin/env bash\necho 0123456789abcdef0123456789abcdef01234567\n")
        self.write("hack/e2e/image-exists.py", '#!/usr/bin/env bash\necho "image $*" >>"$CALLS"\nexit "${IMAGE_STATUS:-0}"\n')
        self.write("hack/vke-version.py", "#!/usr/bin/env bash\necho v1.36.8+1\n")
        self.write("hack/e2e/pools.py", '#!/usr/bin/env bash\necho "pools $*" >>"$CALLS"\necho "POOLS $VKE_CLUSTER_ID"\nexit "${POOLS_STATUS:-0}"\n')
        self.write("hack/e2e/survey.py", '#!/usr/bin/env bash\necho "survey $*" >>"$CALLS"\necho "$SURVEY_OUT"\nexit "${SURVEY_STATUS:-0}"\n')
        self.write("bin/make", '#!/usr/bin/env bash\necho "make $*" >>"$CALLS"\nexit "${MAKE_STATUS:-0}"\n')
        self.write("bin/chainsaw", '#!/usr/bin/env bash\necho "chainsaw $*" >>"$CALLS"\nexit "${CHAINSAW_STATUS:-0}"\n')
        self.write("hack/cleanup-account.py", '#!/usr/bin/env bash\necho "cleanup $*" >>"$CALLS"\necho "WHAT IS LEFT"\nexit "${CLEANUP_STATUS:-1}"\n')

    def write(self, path, text):
        path = self.dir / path
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(text)
        path.chmod(0o755)

    def run_script(self, name, **env):
        calls = self.dir / "calls"
        calls.write_text("")
        done = subprocess.run([str(self.dir / "hack/e2e" / name)], text=True, timeout=60, check=False,
                              stdout=subprocess.PIPE, stderr=subprocess.STDOUT, env={
                                  "PATH": f"{self.dir}/bin:/usr/bin:/bin", "HOME": str(self.dir), "CALLS": str(calls),
                                  "HELM": f"{self.dir}/bin/helm", "VULTR_API_KEY": "fake", "HANG": "nothing",
                                  "E2E_STATE_DIR": str(self.state), "E2E_LABEL": "karpenter-test-x", **env})
        return done.returncode, done.stdout, calls.read_text()

    def suite(self, **env):
        return self.run_script("suite.sh", **{"CHAINSAW": "chainsaw --some-flag", "VKE_CLUSTER_ID": "c-1", **env})

    def test_the_suite_has_a_nodepool_for_vke_pods_only_while_it_runs(self):
        for result in ("0", "3"):
            status, _, calls = self.suite(CHAINSAW_STATUS=result)
            self.assertEqual(status, int(result))
            apply, run, delete, wait = calls.splitlines()
            self.assertEqual(apply, "kubectl apply -f test/e2e/common/nodepool.yaml")
            self.assertEqual(run, "chainsaw --some-flag test test/e2e --config .chainsaw.yaml --selector all=true")
            self.assertTrue(delete.startswith("kubectl delete nodepools.karpenter.sh e2e-vke-pods "))
            self.assertTrue(wait.startswith("pools --nodepool e2e-vke-pods --expect 0 "))

    def test_the_suite_fails_when_a_node_for_vke_pods_stays(self):
        status, text, _ = self.suite(POOLS_STATUS="1")
        self.assertEqual(status, 1)
        self.assertIn("hack/e2e/down.sh", text)
        self.assertEqual(self.suite(POOLS_STATUS="1", CHAINSAW_STATUS="3")[0], 3)

    def test_gpu_and_overlay_scenarios_run_without_that_nodepool(self):
        for selector in ("gpu=true", "overlay=true"):
            status, _, calls = self.suite(E2E_SELECTOR=selector, CHAINSAW_STATUS="3")
            self.assertEqual(status, 3)
            self.assertEqual(calls, "kubectl delete nodepools.karpenter.sh e2e-vke-pods --ignore-not-found --wait=false\n"
                                    f"chainsaw --some-flag test test/e2e --config .chainsaw.yaml --selector {selector}\n")

    def test_the_suite_stops_at_once_when_that_nodepool_cannot_be_made(self):
        status, _, calls = self.suite(KUBECTL_APPLY_STATUS="1")
        self.assertEqual(status, 1)
        self.assertEqual(len(calls.splitlines()), 1)

    def test_the_suite_needs_its_settings(self):
        for name in ("VULTR_API_KEY", "VKE_CLUSTER_ID", "CHAINSAW"):
            status, text, calls = self.suite(**{name: ""})
            self.assertNotEqual(status, 0)
            self.assertIn(name, text)
            self.assertEqual(calls, "")

    def cluster_exists(self):
        (self.state / "terraform.tfstate").write_text("{}")
        (self.state / "kubeconfig").write_text("config")

    def test_up_creates_nothing_without_the_image_of_the_commit(self):
        status, _, calls = self.run_script("up.sh", IMAGE_STATUS="1")
        self.assertEqual(status, 1)
        self.assertEqual(calls, "image ghcr.io/kyleroot/karpenter-provider-vultr:sha-0123456\n")
        _, _, calls = self.run_script("up.sh", IMAGE_STATUS="1", E2E_IMAGE_TAG="v1")
        self.assertIn("karpenter-provider-vultr:v1\n", calls)

    def test_up_takes_a_region(self):
        for env, want in (({}, "ewr"), ({"E2E_REGION": "lhr"}, "lhr")):
            _, _, calls = self.run_script("up.sh", **env)
            self.assertRegex(calls, rf"terraform .* apply .*-var region={want} ")

    def test_up_makes_private_nodes_unless_told_otherwise(self):
        status, text, calls = self.run_script("up.sh")
        self.assertEqual(status, 0, text)
        self.assertRegex(calls, r"terraform .* apply .*-var private_nodes=true ")
        self.assertIn("call out from 192.0.2.7", text)
        self.assertIn("$12 a month", text)
        status, text, calls = self.run_script("up.sh", E2E_PRIVATE_NODES="false")
        self.assertEqual(status, 0, text)
        self.assertRegex(calls, r"terraform .* apply .*-var private_nodes=false ")
        self.assertNotIn("call out from", text)
        status, _, calls = self.run_script("up.sh", E2E_PRIVATE_NODES="yes")
        self.assertEqual((status, calls), (2, ""))

    def test_up_says_how_to_remove_this_cluster_and_no_other(self):
        state = self.dir / "a state"
        for status in ("0", "1"):
            _, text, _ = self.run_script("up.sh", E2E_STATE_DIR=str(state), POOLS_STATUS=status)
            line = next(l for l in text.splitlines() if l.strip().endswith("hack/e2e/down.sh"))
            command = line[line.index("E2E_LABEL="):].replace("hack/e2e/down.sh", 'printf "%s|%s" "$E2E_LABEL" "$E2E_STATE_DIR"')
            # What a shell makes of the line, without the settings of up.sh.
            said = subprocess.run(["bash", "-c", command.replace(" printf", "; printf", 1)], text=True, capture_output=True, check=True).stdout
            self.assertEqual(said, f"karpenter-test-x|{state}")

    GPU = {"KUBECONFIG": "config", "VKE_CLUSTER_ID": "cluster-1", "E2E_GPU_MAX_COST": "1"}

    def test_gpu_launches_nothing_without_a_limit_or_above_it(self):
        env = {k: v for k, v in self.GPU.items() if k != "E2E_GPU_MAX_COST"}
        status, out, calls = self.run_script("gpu.sh", **env)
        self.assertNotEqual(status, 0)
        self.assertIn("E2E_GPU_MAX_COST", out)
        self.assertEqual(calls, "")
        status, _, calls = self.run_script("gpu.sh", SURVEY_STATUS="1", **self.GPU)
        self.assertEqual(status, 1)
        self.assertIn("survey --region ord --plans vcg-a16-6c-60g-16vram --hours 2 --max-total 1\n", calls)
        self.assertNotIn("helm", calls)
        self.assertNotIn("make", calls)

    def test_gpu_allows_only_the_plan_in_the_scenario(self):
        script = (HACK / "e2e/gpu.sh").read_text()
        nodepools = (HACK.parent / "test/e2e/gpu-scale-up-down/nodepools.yaml").read_text()
        self.assertEqual(re.search(r"^plan=(\S+)", script, re.M).group(1),
                         re.search(r"instance-type\n\s+operator: In\n\s+values: \[\"([^\",]+)\"\]", nodepools).group(1))

    def test_gpu_always_removes_the_node_and_turns_gpu_plans_off(self):
        for made, want in (("0", 0), ("2", 2)):
            status, _, calls = self.run_script("gpu.sh", MAKE_STATUS=made, **self.GPU)
            self.assertEqual(status, want)
            order = [calls.index(x) for x in (
                r"allowedPlanTypes=vc2\,vhf\,vhp\,voc\,vdm ", "E2E_SELECTOR=gpu=true", "delete nodepools.karpenter.sh e2e-gpu ",
                "pools --nodepool e2e-gpu --expect 0", "allowedPlanTypes= ")]
            self.assertEqual(order, sorted(order))

    @staticmethod
    def overlay_prices(vc2, vhf):
        """What the real survey.py prints for the two plans."""
        plans = [{"id": f"{family}-2c-2gb", "type": family, "vcpu_count": 2, "ram": 2048, "disk": 1, "deploy_ondemand": True,
                  "storage_type": "local_storage", "hourly_cost": 9, "location_cost": {"ord": {"hourly_cost": cost}}}
                 for family, cost in (("vc2", vc2), ("vhf", vhf))]
        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            survey.main(["--region", "ord", "--plans", "vc2-2c-2gb,vhf-2c-2gb"],
                        fetch=lambda path: {"plans": plans} if path.startswith("/plans") else {"available_plans": [p["id"] for p in plans]})
        return out.getvalue()

    @property
    def OVERLAY(self):
        return {"KUBECONFIG": "config", "VKE_CLUSTER_ID": "cluster-1", "SURVEY_OUT": self.overlay_prices(0.021, 0.025)}

    OVERLAY_NODEPOOLS = ("e2e-overlay-price", "e2e-overlay-control", "e2e-overlay-resource")

    def test_overlay_changes_nothing_if_a_plan_is_out_of_stock(self):
        status, _, calls = self.run_script("overlay.sh", SURVEY_STATUS="1", **self.OVERLAY)
        self.assertEqual(status, 1)
        self.assertIn("survey --region ord --plans vc2-2c-2gb,vhf-2c-2gb\n", calls)
        for command in ("helm", "make", "delete"):
            self.assertNotIn(command, calls)

    def test_overlay_changes_nothing_if_the_prices_do_not_suit(self):
        for vc2, vhf in ((0.025, 0.021), (0.025, 0.025), (0.02, 0.04), (0.02, 0.05)):
            status, out, calls = self.run_script("overlay.sh", **{**self.OVERLAY, "SURVEY_OUT": self.overlay_prices(vc2, vhf)})
            self.assertEqual(status, 1)
            self.assertIn("do not suit", out)
            for command in ("helm", "make", "delete"):
                self.assertNotIn(command, calls)

    def test_overlay_has_one_limit_for_all_the_nodes_to_go(self):
        self.write("hack/e2e/pools.py", '#!/usr/bin/env bash\necho "pools $*" >>"$CALLS"\nsleep 2\nexit 1\n')
        _, _, calls = self.run_script("overlay.sh", E2E_OVERLAY_REMOVE_LIMIT="3", **self.OVERLAY)
        waits = [int(w) for w in re.findall(r"^pools .*--wait (\d+)", calls, re.M)]
        self.assertEqual(len(waits), 3)
        self.assertGreater(waits[0], waits[1])
        self.assertEqual(waits[2], 0)

    def test_overlay_knows_what_the_scenarios_make(self):
        script = (HACK / "e2e/overlay.sh").read_text()
        plans, nodepools, removed = set(), set(), set()
        for path in sorted((HACK.parent / "test/e2e").glob("overlay-*/*.yaml")):
            text = path.read_text()
            if path.name.startswith("nodepool"):
                nodepools.update(re.findall(r"^kind: NodePool\nmetadata:\n  name: (\S+)", text, re.M))
                plans.update(*(re.findall(r'"([^"]+)"', v) for v in re.findall(r"instance-type\n\s+operator: In\n\s+values: (.+)", text)))
            elif not path.name.startswith("assert") and path.name != "chainsaw-test.yaml":
                removed.update(re.findall(r"^kind: (?:DaemonSet|NodeOverlay)\nmetadata:\n  name: (\S+)", text, re.M))
        self.assertEqual(set(re.search(r"^plans=(\S+)", script, re.M).group(1).split(",")), plans)
        self.assertEqual(set(re.search(r"^nodepools=\((.+)\)", script, re.M).group(1).split()), nodepools)
        self.assertEqual(nodepools, set(self.OVERLAY_NODEPOOLS))
        self.assertEqual(len(removed), 3)
        _, _, calls = self.run_script("overlay.sh", **self.OVERLAY)
        for name in removed:
            self.assertRegex(calls, rf"kubectl .*delete .* {name} ")

    def test_overlay_always_removes_the_nodes_and_turns_the_gate_off(self):
        for made, want in (("0", 0), ("2", 2)):
            status, _, calls = self.run_script("overlay.sh", MAKE_STATUS=made, **self.OVERLAY)
            self.assertEqual(status, want)
            order = [calls.index(x) for x in (
                "featureGates.nodeOverlay=true ", "E2E_SELECTOR=overlay=true", "delete nodepools.karpenter.sh e2e-overlay-price ",
                *(f"pools --nodepool {name} --expect 0" for name in self.OVERLAY_NODEPOOLS),
                "delete nodeoverlays.karpenter.sh ", "featureGates.nodeOverlay=false ")]
            self.assertEqual(order, sorted(order))

    def test_overlay_fails_loudly_if_a_node_is_left(self):
        status, out, calls = self.run_script("overlay.sh", POOLS_STATUS="1", **self.OVERLAY)
        self.assertEqual(status, 1)
        for name in self.OVERLAY_NODEPOOLS:
            self.assertIn(f"A NODE OF {name} IS LEFT", out)
        self.assertIn("featureGates.nodeOverlay=false ", calls)

    def test_overlay_says_if_the_gate_stays_on(self):
        self.write("bin/helm", '#!/usr/bin/env bash\necho "helm $*" >>"$CALLS"\ncase "$*" in *nodeOverlay=false*) exit 1 ;; esac\n')
        status, out, _ = self.run_script("overlay.sh", **self.OVERLAY)
        self.assertEqual(status, 1)
        self.assertIn("feature gate is still on", out)

    def survey_sh(self, up="", run="", down="", **env):
        """survey.sh, with up.sh, the survey and down.sh as stand-ins."""
        for name, body in (("up.sh", up), ("survey-run.py", run), ("down.sh", down)):
            self.write(f"hack/e2e/{name}", f'#!/usr/bin/env bash\necho "{name} $E2E_LABEL $E2E_REGION ${{VKE_CLUSTER_ID:-}} $*" >>"$CALLS"\n{body}\n')
        status, out, calls = self.run_script("survey.sh", **{"E2E_SURVEY_MAX_COST": "10", **env})
        return status, out, [line for line in calls.splitlines() if not line.startswith("terraform")]

    def test_survey_makes_a_cluster_of_its_own_and_destroys_it(self):
        status, _, calls = self.survey_sh()
        self.assertEqual(status, 0)
        self.assertEqual(calls, [
            "survey --region waw --per-size --max-hourly 1 --max-total 10",
            "up.sh karpenter-survey waw  ",
            f"survey-run.py karpenter-survey waw cluster-1 run --per-size --max-hourly 1 --max-total 10 {self.state}/survey/results.jsonl",
            "down.sh karpenter-survey waw cluster-1 "])
        self.assertFalse("karpenter-test-e2e".startswith("karpenter-survey"))  # down.sh deletes by the beginning of a name

    def test_survey_destroys_the_cluster_after_any_failure(self):
        for failing in ({"up": "exit 3"}, {"run": "exit 3"}):
            status, _, calls = self.survey_sh(**failing)
            self.assertEqual((status, calls[-1].split()[0]), (3, "down.sh"))
        status, out, _ = self.survey_sh(down="exit 1")
        self.assertEqual(status, 1)
        self.assertIn("TEARDOWN FAILED", out)

    def test_survey_interrupted_lets_the_step_end_and_then_destroys_the_cluster(self):
        # Two signals: one while the survey runs, one while it removes its nodes.
        waits = "trap 'touch \"$CALLS.1\"' TERM; kill -TERM $PPID; until [ -e \"$CALLS.1\" ]; do sleep 0.1; done; " \
                "kill -TERM $PPID; sleep 0.5; echo removed >>\"$CALLS\"; exit 1"
        for step in ("up", "run"):
            (self.dir / "calls.1").unlink(missing_ok=True)
            status, _, calls = self.survey_sh(**{step: waits})
            self.assertEqual(status, 130)
            self.assertEqual([c.split()[0] for c in calls[-2:]], ["removed", "down.sh"])

    def test_survey_creates_nothing_for_a_dry_run_or_above_the_ceiling_or_beside_a_cluster(self):
        self.assertEqual(self.survey_sh(E2E_SURVEY_DRY_RUN="1", VULTR_API_KEY="")[::2],
                         (0, ["survey --region waw --per-size --max-hourly 1 --max-total 10"]))
        self.assertEqual(self.survey_sh(E2E_SURVEY_MAX_COST="")[::2], (1, []))
        status, _, calls = self.survey_sh(SURVEY_STATUS="1")
        self.assertEqual((status, len(calls)), (1, 1))
        (self.state / "survey").mkdir(exist_ok=True)
        (self.state / "survey/terraform.tfstate").write_text("{}")
        status, out, calls = self.survey_sh(OLD_CLUSTER="vultr_kubernetes.test")
        self.assertEqual((status, len(calls)), (1, 1))
        self.assertIn("holds a cluster from an earlier run", out)

    def test_gpu_fails_loudly_if_a_node_pool_is_left(self):
        status, out, calls = self.run_script("gpu.sh", POOLS_STATUS="1", **self.GPU)
        self.assertEqual(status, 1)
        self.assertIn("A GPU NODE POOL IS LEFT", out)
        self.assertIn("allowedPlanTypes= ", calls)

    def test_down_removes_volumes_and_load_balancers_before_the_cluster(self):
        self.cluster_exists()
        _, text, calls = self.run_script("down.sh", BALANCER="web")
        for deleted in ("delete deployments.apps --all", "delete service web", "delete pvc --all", "delete nodepools.karpenter.sh --all"):
            self.assertLess(calls.index(deleted), calls.index(" destroy "), deleted)
        self.assertNotIn("STILL THERE", text)

    def test_down_names_volumes_that_stay_or_cannot_be_asked_about(self):
        for env, said in (({"VOLUME": "PersistentVolume vol-1"}, "vol-1"), ({"VOLUMES_FAIL": "1"}, "did not answer about volumes")):
            self.cluster_exists()
            _, text, calls = self.run_script("down.sh", E2E_VOLUME_LIMIT="0", **env)
            self.assertIn("STILL THERE after 0 seconds", text)
            self.assertIn(said, text)
            self.assertIn(" destroy ", calls)

    def test_up_succeeds(self):
        status, text, calls = self.run_script("up.sh")
        self.assertEqual(status, 0, text)
        self.assertIn("is up and billing", text)
        self.assertIn("pools --wait-active --wait 900", calls)
        self.assertNotIn("cleanup", calls)

    def test_up_stops_at_a_pool_that_never_becomes_active(self):
        status, text, calls = self.run_script("up.sh", POOLS_STATUS="1")
        self.assertEqual(status, 1)
        self.assertIn("BRING-UP FAILED while waiting for the cluster's node pools", text)
        self.assertIn("WHAT IS LEFT", text)
        self.assertIn("hack/e2e/down.sh", text)
        self.assertNotIn("helm", calls)
        # It lists, and leaves deleting to down.sh.
        self.assertIn("cleanup --prefix karpenter-test-x\n", calls)

    def test_up_interrupts_an_apply_that_takes_too_long(self):
        status, text, calls = self.run_script("up.sh", HANG="apply", E2E_APPLY_LIMIT="1")
        self.assertEqual(status, 124, text)
        self.assertIn("interrupted", calls)
        self.assertIn("stopped after 1 seconds", text)
        self.assertIn("WHAT IS LEFT", text)

    def test_up_reports_a_failed_apply_and_a_missing_node(self):
        status, text, _ = self.run_script("up.sh", APPLY_STATUS="1")
        self.assertEqual(status, 1)
        self.assertIn("WHAT IS LEFT", text)
        status, text, _ = self.run_script("up.sh", NO_NODES="1", E2E_NODE_LIMIT="0")
        self.assertEqual(status, 1)
        self.assertIn("no node registered in 0 seconds", text)
        self.assertIn("WHAT IS LEFT", text)

    def test_down_succeeds(self):
        self.cluster_exists()
        status, text, calls = self.run_script("down.sh", CLEANUP_STATUS="0")
        self.assertEqual(status, 0, text)
        self.assertNotIn("STILL THERE", text)
        self.assertIn("cleanup --prefix karpenter-test-x --delete --wait 600\n", calls)
        self.assertFalse((self.state / "kubeconfig.keep").exists())

    def test_down_has_the_clusters_own_network_removed(self):
        cluster = cluster_id(7)
        self.cluster_exists()
        # The first try fails after Terraform has forgotten the cluster.
        _, _, calls = self.run_script("down.sh", CLUSTER_ID=cluster, CLEANUP_STATUS="1")
        self.assertIn(f"cleanup --prefix karpenter-test-x --network-of {cluster} --delete --wait 600\n", calls)
        status, _, calls = self.run_script("down.sh", CLUSTER_ID="", CLEANUP_STATUS="0")
        self.assertEqual(status, 0)
        self.assertIn(f"--network-of {cluster} ", calls)
        # Once nothing is left, the id is forgotten.
        _, text, calls = self.run_script("down.sh", CLUSTER_ID="", CLEANUP_STATUS="0")
        self.assertIn("cleanup --prefix karpenter-test-x --delete --wait 600\n", calls)
        self.assertIn("The cluster's id is not known", text)

    def test_down_names_a_nodeclaim_that_does_not_go_and_exits_with_an_error(self):
        self.cluster_exists()
        status, text, calls = self.run_script("down.sh", CLAIM="nc-1", E2E_DRAIN_LIMIT="0", DESTROY_STATUS="1")
        self.assertEqual(status, 1)
        for said in ("STILL THERE after 0 seconds", "nc-1", "POOLS cluster-1", "destroy FAILED", "WHAT IS LEFT"):
            self.assertIn(said, text)
        self.assertIn("--delete", calls)
        self.assertEqual((self.state / "kubeconfig").read_text(), "config")

    def test_down_does_not_take_a_failed_request_for_no_nodeclaims(self):
        self.cluster_exists()
        _, text, _ = self.run_script("down.sh", CLAIMS_FAIL="1", E2E_DRAIN_LIMIT="0")
        self.assertIn("STILL THERE", text)
        # Without Karpenter's CRDs the request fails too, and nothing is waited for.
        self.cluster_exists()
        _, text, _ = self.run_script("down.sh", CLAIMS_FAIL="1", NO_CRD="1", E2E_DRAIN_LIMIT="0")
        self.assertNotIn("STILL THERE", text)

    def test_down_interrupts_a_destroy_that_takes_too_long(self):
        self.cluster_exists()
        status, text, calls = self.run_script("down.sh", HANG="destroy", E2E_DESTROY_LIMIT="1")
        self.assertEqual(status, 1)
        self.assertIn("interrupted", calls)
        self.assertIn("took more than 1 seconds", text)
        self.assertIn("cleanup", calls)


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
        pool = orphan.body()
        self.assertEqual((pool["node_quantity"], pool["min_nodes"], pool["max_nodes"], pool["auto_scaler"]), (1, 1, 1, False))
        self.assertEqual(pool["labels"]["karpenter.ksroot.com/managed"], "shared")
        self.assertEqual(pool["labels"]["karpenter.ksroot.com/pool-key"], pools.ORPHAN_KEY)
        self.assertEqual(pool["taints"][0]["effect"], "NoSchedule")
        # What the provider's own garbage collection looks for.
        self.assertEqual(pools.managed([pool]), [pool])

    def test_delete_only_ever_picks_the_tests_own_pools(self):
        managed = "karpenter.ksroot.com/managed"
        key = "karpenter.ksroot.com/pool-key"
        self.assertEqual(orphan.mine([
            {"id": "ours", "labels": {managed: "shared", key: "e2e-orphan"}},
            {"id": "another-test", "labels": {managed: "shared", key: "0123456789abcdef"}},
            {"id": "unmanaged-lookalike", "labels": {key: "e2e-orphan"}},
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


def claim(name, nodepool, created, registered=None, ready=None, node="", cpu="1700m"):
    conditions = [{"type": t, "status": "True" if at else "Unknown", "lastTransitionTime": at or created}
                  for t, at in (("Registered", registered), ("Ready", ready))]
    return {"metadata": {"name": name, "creationTimestamp": created,
                         "labels": {record.NODEPOOL: nodepool, record.TYPE: "vc2-2c-4gb"}},
            "status": {"nodeName": node, "conditions": conditions, "allocatable": {"cpu": cpu, "memory": "3Gi"}}}


def node(name, cpu="1800m", labels=None):
    return {"metadata": {"name": name, "labels": {record.NODEPOOL: "e2e-a"} if labels is None else labels},
            "status": {"allocatable": {"cpu": cpu, "memory": "3500Mi"}}}


def pod(name, on, owner="ReplicaSet", namespace="kube-system"):
    return {"metadata": {"name": name, "namespace": namespace, "ownerReferences": [{"kind": owner}]}, "spec": {"nodeName": on}}


class Record(unittest.TestCase):
    T0, T1, T2 = "2026-12-22T10:00:00Z", "2026-12-22T10:03:30Z", "2026-12-22T10:04:00Z"

    def report(self, *looks):
        out = io.StringIO()
        record.report(record.merge(json.loads(json.dumps(look)) for look in looks), out)
        return out.getvalue()

    def test_what_is_seen_outlives_the_node(self):
        up = record.reduce([claim("a-1", "e2e-a", self.T0, self.T1, self.T2, "n1")], [node("n1"), node("system", labels={})],
                           [pod("calico-typha-x", "n1"), pod("calico-node-x", "n1", "DaemonSet"),
                            pod("coredns-x", "system"), pod("workload", "n1", namespace="default")])
        text = self.report(up, record.reduce([], [], []))
        self.assertIn("registered 210 s", text)
        self.assertIn("ready 240 s", text)
        self.assertIn("cpu 1700m / 1800m", text)
        self.assertNotIn("TOO HIGH", text)
        self.assertIn("calico-typha-x", text)
        for other in ("calico-node-x", "coredns-x", "workload"):
            self.assertNotIn(other, text)

    def test_the_first_ready_time_is_kept_when_a_node_goes_away_and_comes_back(self):
        looks = [record.reduce([claim("a-1", "e2e-a", self.T0, self.T1, ready, "n1")], [], [])
                 for ready in (self.T1, None, self.T2)]
        self.assertIn("ready 210 s", self.report(*looks))

    def test_an_estimate_above_the_real_figure_is_marked(self):
        text = self.report(record.reduce([claim("a-1", "e2e-a", self.T0, node="n1", cpu="2")], [node("n1")], []))
        self.assertIn("ESTIMATE TOO HIGH: cpu", text)

    def test_slow_nodes_are_pointed_out(self):
        late = "2026-12-22T10:13:03Z"
        text = self.report(record.reduce([claim("quick", "e2e-a", self.T0, self.T1), claim("late", "e2e-a", self.T0, late),
                                          claim("lost", "e2e-a", self.T0)], [], []))
        self.assertIn("late: SLOW NODE, registered after 783 s", text)
        self.assertIn("lost: never seen to register", text)
        self.assertNotIn("quick: ", text)
        self.assertEqual(text.count("SLOW NODE"), 1)

    def test_property_a_node_is_slow_only_above_the_limit(self):
        start = datetime.datetime(2026, 12, 22, 10, tzinfo=datetime.timezone.utc)
        rng = random.Random(86)
        for s in [record.SLOW, record.SLOW + 1] + [rng.randrange(1200) for _ in range(200)]:
            at = (start + datetime.timedelta(seconds=s)).strftime("%Y-%m-%dT%H:%M:%SZ")
            text = self.report(record.reduce([claim("a-1", "e2e-a", self.T0, at)], [], []))
            self.assertEqual("SLOW NODE" in text, s > record.SLOW, s)

    def test_nothing_seen(self):
        self.assertIn("none seen", self.report())

    def test_property_quantities(self):
        rng = random.Random(20)
        for _ in range(500):
            n = rng.randint(0, 10**6)
            self.assertEqual(record.quantity(str(n)), n)
            self.assertAlmostEqual(record.quantity(f"{n}m"), n / 1000)
            self.assertEqual(record.quantity(f"{n}Mi"), record.quantity(f"{n * 1024}Ki"))
            self.assertAlmostEqual(record.quantity(f"{n}e3"), record.quantity(f"{n}k"))
            junk = "".join(rng.choice("0123456789.mkMGiKe+- x") for _ in range(rng.randint(0, 8)))
            self.assertIsInstance(record.quantity(junk), (float, type(None)))
        for bad in ("", None, "1.2.3", "Mi", "-1", "12 Mi"):
            self.assertIsNone(record.quantity(bad))


class ImageExists(unittest.TestCase):
    NAME = "ghcr.io/owner/name:sha-1234567"

    def test_the_token_goes_only_to_the_token_request(self):
        asked = []

        def urlopen(request, timeout):
            asked.append(request)
            return io.BytesIO(b'{"token": "bearer"}')
        self.assertIsNone(image.problem(self.NAME, "me", "secret", urlopen))
        self.assertIn("scope=repository%3Aowner%2Fname%3Apull", asked[0].full_url)
        self.assertTrue(asked[0].get_header("Authorization").startswith("Basic "))
        self.assertEqual(asked[1].full_url, "https://ghcr.io/v2/owner/name/manifests/sha-1234567")
        self.assertEqual(asked[1].get_header("Authorization"), "Bearer bearer")

    def test_a_missing_or_private_image_is_a_problem(self):
        def urlopen(request, timeout):
            raise urllib.error.HTTPError(request.full_url, 403, "denied", {}, io.BytesIO())
        self.assertIn("HTTP 403; a private image needs GHCR_USERNAME", image.problem(self.NAME, urlopen=urlopen))
        self.assertNotIn("needs GHCR", image.problem(self.NAME, "me", "secret", urlopen))

    def test_only_a_full_ghcr_name_is_accepted(self):
        for bad in ("ghcr.io/owner/name", "docker.io/owner/name:tag", "ghcr.io/name", "", "ghcr.io/:tag"):
            self.assertIsNone(image.split(bad), bad)


class ImageWorkflow(unittest.TestCase):
    """up.sh runs the image the image workflow published for the commit, so
    the two have to agree on when there is one and on what it is called."""
    ROOT = HACK.parent
    WORKFLOWS = ROOT / ".github/workflows"

    def test_every_push_to_main_and_no_pull_request_is_published(self):
        text = (self.WORKFLOWS / "image.yml").read_text()
        triggers = text.split("\non:\n")[1].split("\npermissions:")[0]
        self.assertIn("  push:\n    branches: [main]\n", triggers)
        self.assertNotIn("pull_request", triggers)
        self.assertNotIn("paths", triggers)

    def test_the_tag_is_the_one_up_sh_looks_for(self):
        text = (self.WORKFLOWS / "image.yml").read_text()
        self.assertIn("type=sha,format=short\n", text)
        self.assertIn("DOCKER_METADATA_SHORT_SHA_LENGTH: 7\n", text)
        self.assertIn("sha-$(git -C \"$root\" rev-parse HEAD | cut -c1-7)", (HACK / "e2e/up.sh").read_text())

    def test_no_other_workflow_may_write_packages(self):
        writers = [p.name for p in self.WORKFLOWS.glob("*.y*ml") if "packages: write" in p.read_text()]
        self.assertEqual(writers, ["image.yml"])


class Survey(unittest.TestCase):
    @staticmethod
    def plan(id_, family="vc2", cost=0.1, vcpus=1, **more):
        return {"id": id_, "type": family, "vcpu_count": vcpus, "ram": 4096, "disk": 50, "deploy_ondemand": True,
                "storage_type": "local_storage", "hourly_cost": cost, "location_cost": {}, **more}

    def run_survey(self, *args, plans, stock):
        def fetch(path):
            if path.startswith("/plans"):
                return {"plans": plans}
            if path.startswith("/regions?"):
                return {"regions": [{"id": "ewr", "options": ["kubernetes"]}, {"id": "xxx", "options": []}]}
            self.assertEqual(path, "/regions/ewr/availability")
            return {"available_plans": stock}
        out, err = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            status = survey.main(list(args), fetch, lambda _: None)
        return status, out.getvalue(), err.getvalue()

    def test_it_leaves_out_what_the_provider_never_offers(self):
        plans = [self.plan("ok"), self.plan("small", ram=1024), self.plan("block", storage_type="block_storage"),
                 self.plan("free", 0), self.plan("later", deploy_ondemand=False), self.plan("gpu", "vdm")]
        plans[3]["hourly_cost"] = 0
        self.assertEqual([p["id"] for p in survey.choose(plans, "ewr", ["vc2"])], ["ok"])

    def test_a_regional_price_counts(self):
        plans = [self.plan("a", location_cost={"sao": {"hourly_cost": 0.3}})]
        self.assertEqual(survey.choose(plans, "sao", ["vc2"], max_hourly=0.2), [])
        self.assertEqual(len(survey.choose(plans, "ewr", ["vc2"], max_hourly=0.2)), 1)

    def test_one_plan_for_each_size_is_the_cheapest(self):
        rng = random.Random(1)
        for _ in range(200):
            plans = [self.plan(f"p{i}", rng.choice(["vc2", "voc"]), rng.randint(1, 9) / 10, rng.randint(1, 3)) for i in range(rng.randint(0, 12))]
            chosen = survey.choose(plans, "ewr", ["vc2", "voc"], per_size=True)
            size = lambda p: (p["type"], p["vcpu_count"])
            self.assertEqual({size(p): p["hourly_cost"] for p in chosen},
                             {s: min(p["hourly_cost"] for p in plans if size(p) == s) for s in {size(p) for p in plans}})
            self.assertEqual(len(chosen), len({size(p) for p in chosen}))

    def test_the_total_counts_started_hours_of_plans_in_stock(self):
        status, out, _ = self.run_survey("--hours", "2", plans=[self.plan("a", cost=0.5), self.plan("b", cost=3)], stock=["a"])
        self.assertEqual(status, 0)
        self.assertRegex(out, r"total +1 +\$1\.00")
        self.assertRegex(out, r" b .*OUT OF STOCK")

    def test_a_named_plan_must_be_in_stock_and_within_the_limit(self):
        plans = [self.plan("a", "vdm", 0.5)]
        self.assertEqual(self.run_survey("--plans", "a", "--max-total", "0.5", plans=plans, stock=["a"])[0], 0)
        self.assertEqual(self.run_survey("--plans", "a", "--max-total", "0.4", plans=plans, stock=["a"])[0], 1)
        self.assertEqual(self.run_survey("--plans", "a", plans=plans, stock=[])[0], 1)
        self.assertEqual(self.run_survey("--plans", "gone", plans=plans, stock=["a", "gone"])[0], 1)

    def test_regions_lists_those_with_kubernetes(self):
        _, out, _ = self.run_survey("--regions", plans=[self.plan("a"), self.plan("b")], stock=["b"])
        self.assertEqual(out, "ewr  1 of 2\n")

    def test_no_answer_is_not_a_price_of_nothing(self):
        def fetch(path):
            raise OSError("down")
        with contextlib.redirect_stderr(io.StringIO()):
            self.assertEqual(survey.main([], fetch), 2)


class SurveyWorld:
    """Vultr, a cluster with Karpenter, and a clock that only sleeping moves.
    A pool is made at once and its node is ready after `ready` seconds."""

    def __init__(self, plans, ready=240):
        self.plans, self.ready = plans, ready
        self.stock = {p["id"] for p in plans}
        self.time, self.live, self.launches, self.billed, self.most = 1e9, {}, [], 0.0, 0
        self.refused, self.never, self.stuck, self.slow, self.deaf = set(), set(), set(), set(), False
        self.at = lambda world: None  # called at each sleep

    def now(self):
        return self.time

    def sleep(self, seconds):
        self.time += seconds
        self.at(self)

    def offers(self, region):
        if self.deaf:
            raise OSError("no answer")
        return self.plans, self.stock

    def names(self, refused):
        return {survey_run.PREFIX + n for n in self.live if refused or n not in self.refused}

    def pools(self):
        if self.deaf:
            raise OSError("no answer")
        return self.names(False)

    def nodepools(self):
        return self.names(True)

    def launch(self, name, plan):
        assert plan["id"] not in self.live
        self.live[plan["id"]] = self.time
        self.launches.append(plan["id"])
        self.most = max(self.most, len(self.live))

    def look(self, name):
        name = name.removeprefix(survey_run.PREFIX)
        if name not in self.live or name in self.refused | self.never or self.time - self.live[name] < self.ready + 60 * (name in self.slow):
            return None, None
        return SurveyRun.CLAIM, SurveyRun.node()

    def remove(self, name):
        name = name.removeprefix(survey_run.PREFIX)
        if name in self.live and name not in self.stuck:
            started = self.live.pop(name)
            if name not in self.refused:
                price = next(p["hourly_cost"] for p in self.plans if p["id"] == name)
                self.billed += price * survey_run.hours(self.time - started)


class SurveyRun(unittest.TestCase):
    CLAIM = {"metadata": {"creationTimestamp": "2026-12-25T10:00:00Z"}, "status": {
        "capacity": {"cpu": "2"}, "allocatable": {"cpu": "1800m", "memory": "3Gi"},
        "conditions": [{"type": t, "status": "True", "lastTransitionTime": f"2026-12-25T10:0{m}:00Z"} for t, m in (("Registered", 3), ("Initialized", 4))]}}

    @staticmethod
    def node(gpu="false", gpu_owner="vke"):
        entry = lambda manager, *labels: {"manager": manager, "fieldsV1": {"f:metadata": {"f:labels": {"f:" + l: {} for l in labels}}}}
        return {"metadata": {"labels": {"karpenter.sh/registered": "true", "vke.vultr.com/gpu": gpu, "vultr.com/baremetal": "false"},
                             "managedFields": [entry("vke", "vultr.com/baremetal"), entry("karp", "karpenter.sh/registered"), entry(gpu_owner, "vke.vultr.com/gpu")]},
                "status": {"capacity": {"cpu": "2"}, "allocatable": {"cpu": "1800m", "memory": "3100Mi"}, "conditions": [{"type": "Ready", "status": "True"}]}}

    def setUp(self):
        self.dir = pathlib.Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, self.dir)
        self.file = str(self.dir / "results.jsonl")

    @staticmethod
    def plans(n, cost=0.5):
        return [Survey.plan(f"p{i}", cost=cost) for i in range(n)]

    def survey(self, world, total=100, again=False):
        self.said = []
        return survey_run.Survey(world, survey_run.Results(self.file), "waw", lambda plans: list(plans), total, again, self.said.append)

    def status(self):
        return {n: line["status"] for n, line in survey_run.Results(self.file).last().items()}

    def test_what_vultr_has_is_traced_to_the_surveys_nodepools(self):
        pool = Pools.pool
        ours = survey_run.PREFIX
        owners = {"n1": (ours + "p1", "nc-1"), "n2": ("e2e-baseline", "nc-2")}
        self.assertEqual(survey_run.on_vultr([
            pool("a", "n1", plan="p1"),
            pool("b", "n2", plan="p2"),            # another test's
            pool("c", "n3", plan="p3"),            # launched, and no NodeClaim says so
            pool("d", plan="p4"),                  # no node yet, or none any more
            pool("system", "n9", plan="p5", labels={}),
        ], owners), {ours + "p1", ours + "p3", ours + "p4"})
        self.assertEqual(survey_run.on_vultr([], owners), set())

    def test_every_plan_is_launched_once_and_removed(self):
        world = SurveyWorld(self.plans(7))
        self.assertTrue(self.survey(world).run())
        self.assertEqual(sorted(world.launches), [f"p{i}" for i in range(7)])
        self.assertEqual((world.most, world.live), (3, {}))
        self.assertEqual(set(self.status().values()), {"measured"})
        self.assertAlmostEqual(survey_run.Results(self.file).spent(), world.billed)

    def test_done_plans_are_not_launched_again(self):
        self.assertTrue(self.survey(SurveyWorld(self.plans(3))).run())
        world = SurveyWorld(self.plans(5))
        self.assertTrue(self.survey(world).run())
        self.assertEqual(world.launches, ["p3", "p4"])
        self.assertAlmostEqual(survey_run.Results(self.file).spent(), 2.5)

    def test_it_stops_before_the_ceiling_and_counts_earlier_runs(self):
        for _ in range(2):
            world = SurveyWorld(self.plans(9))
            self.assertFalse(self.survey(world, total=2.2).run())
            self.assertEqual(world.live, {})
        self.assertEqual(world.launches, [])  # the second run had nothing left to spend
        self.assertEqual(len(self.status()), 4)
        self.assertTrue(any("above the limit of $2.20" in s for s in self.said))

    def test_the_ceiling_uses_the_price_of_the_moment(self):
        world = SurveyWorld(self.plans(6))

        def dearer(w):
            w.plans = self.plans(6, cost=2)
        world.at = dearer
        self.assertFalse(self.survey(world, total=3).run())
        self.assertEqual(len(world.launches), 3)

    def test_out_of_stock_and_refused_plans_cost_nothing_and_are_tried_again(self):
        world = SurveyWorld(self.plans(4))
        world.stock.remove("p1")
        world.refused.add("p2")
        self.assertFalse(self.survey(world).run())
        self.assertEqual(self.status(), {"p0": "measured", "p1": "not tested", "p2": "not tested", "p3": "measured"})
        self.assertAlmostEqual(survey_run.Results(self.file).spent(), 1.0)
        world = SurveyWorld(self.plans(4))
        self.assertTrue(self.survey(world).run())
        self.assertEqual(world.launches, ["p1", "p2"])

    def test_a_node_that_is_never_ready_is_removed_and_not_paid_for_again(self):
        world = SurveyWorld(self.plans(3))
        world.never.add("p1")
        self.assertFalse(self.survey(world).run())
        self.assertEqual((self.status()["p1"], world.live), ("never ready", {}))
        world = SurveyWorld(self.plans(3))
        self.assertFalse(self.survey(world).run())
        self.assertEqual(world.launches, [])
        self.assertTrue(self.survey(world, again=True).run())
        self.assertEqual(world.launches, ["p1"])

    def test_three_failures_in_a_row_stop_the_run(self):
        world = SurveyWorld(self.plans(9))
        world.never.update(p["id"] for p in world.plans)
        self.assertFalse(self.survey(world).run())
        self.assertEqual((len(world.launches), world.live), (3, {}))

    def test_a_node_that_does_not_go_stops_the_run_and_is_named(self):
        world = SurveyWorld(self.plans(60))
        world.stuck.add("p1")
        world.slow.add("p2")  # so that the other two nodes do not go at the same moment
        self.assertFalse(self.survey(world).run())
        self.assertEqual(list(world.live), ["p1"])
        self.assertLess(len(world.launches), 20)
        self.assertTrue(any("STILL THERE" in s and "e2e-survey-p1" in s for s in self.said))
        self.assertTrue(survey_run.Results(self.file).last()["p1"]["left"])

    def test_an_interrupt_removes_the_nodes_and_a_second_one_changes_nothing(self):
        for after in (15, 300):
            world, self.file = SurveyWorld(self.plans(9)), str(self.dir / f"{after}.jsonl")
            it = self.survey(world)

            def signals(w):
                if w.time >= 1e9 + after:
                    it.interrupt()
            world.at = signals
            self.assertFalse(it.run())
            self.assertEqual((world.live, survey_run.Results(self.file).open()), ({}, []))
            self.assertLess(world.time, 1e9 + after + 60)  # it does not wait for them to be ready
            self.assertLessEqual(len(world.launches), 6)
            again = SurveyWorld(self.plans(9))
            self.survey(again).run()
            self.assertEqual(set(world.launches) & set(again.launches), set())

    def test_an_unexpected_error_still_removes_the_nodes(self):
        world = SurveyWorld(self.plans(3))
        world.look = mock.Mock(side_effect=RuntimeError("a fault in the script"))
        with self.assertRaises(RuntimeError):
            self.survey(world).run()
        self.assertEqual((len(world.launches), world.live), (1 + 2, {}))

    def test_a_run_that_was_killed_is_cleaned_up_and_counted(self):
        world = SurveyWorld(self.plans(3))
        world.at = mock.Mock(side_effect=SystemError)
        it = self.survey(world)
        it.drain = lambda: None  # killed: nothing is removed
        it.nothing_left = lambda: False
        with self.assertRaises(SystemError):
            it.run()
        self.assertEqual(len(world.live), 3)
        world.at, world.launches = lambda w: None, []
        world.time += 2 * 3600 - 60
        self.assertFalse(self.survey(world).run())
        self.assertEqual((world.live, world.launches), ({}, []))
        self.assertAlmostEqual(survey_run.Results(self.file).spent(), 3 * 2 * 0.5)

    def test_nodes_of_another_file_are_not_touched_nor_added_to(self):
        world = SurveyWorld(self.plans(3))
        world.live["other"] = world.time
        world.plans.append(Survey.plan("other"))
        with self.assertRaises(SystemExit):
            self.survey(world).run()
        self.assertEqual((list(world.live), world.launches), (["other"], []))

    def test_no_answer_from_vultr_is_not_taken_for_nothing_left(self):
        world = SurveyWorld(self.plans(3))

        def deaf(w):
            w.deaf = True
        world.at = deaf
        self.assertFalse(self.survey(world).run())
        self.assertTrue(any("not known" in s for s in self.said))
        self.assertEqual(set(self.status().values()), {"measured"})
        self.assertTrue(all(line["left"] for line in survey_run.Results(self.file).last().values()))

    def test_whatever_happens_the_ceiling_holds_and_nothing_is_left(self):
        for seed in range(300):
            rng = random.Random(seed)
            plans = [Survey.plan(f"p{i}", cost=rng.randint(1, 20) / 10) for i in range(rng.randint(1, 12))]
            self.file = str(self.dir / f"r{seed}.jsonl")
            total, billed, paid = rng.randint(0, 100) / 10, 0.0, []
            for _ in range(3):
                world = SurveyWorld(plans, ready=rng.randint(0, 1500))
                some = lambda: {p["id"] for p in plans if rng.random() < 0.2}
                world.refused, world.never = some(), some()
                world.stock -= some()
                it, stop = self.survey(world, total), rng.choice([None, rng.randint(0, 4000)])

                def signal(w):
                    if stop is not None and w.time > 1e9 + stop:
                        it.interrupt()
                world.at = signal
                it.run()
                billed += world.billed
                paid += [n for n in world.launches if n not in world.refused]
                self.assertEqual(world.live, {}, seed)
                self.assertLessEqual(world.most, 3)
            self.assertLessEqual(billed, total + 1e-6, seed)
            self.assertLessEqual(billed, survey_run.Results(self.file).spent() + 1e-6, seed)
            self.assertEqual(len(paid), len(set(paid)), seed)

    def test_a_label_counts_as_vkes_only_if_vke_set_it(self):
        origins = survey_run.label_origins(self.node())
        self.assertEqual((origins["vke.vultr.com/gpu"], origins["vultr.com/baremetal"]), ("vke", "vke"))
        self.assertEqual(origins["topology.kubernetes.io/region"], "absent")
        self.assertEqual(survey_run.label_origins(self.node(gpu_owner="karp"))["vke.vultr.com/gpu"], "karpenter")
        node = self.node()
        del node["metadata"]["managedFields"]
        self.assertEqual(survey_run.label_origins(node)["vke.vultr.com/gpu"], "not known")

    def test_property_karpenter_may_set_the_type_and_region_and_no_other(self):
        rng = random.Random(84)
        first = ("node.kubernetes.io/instance-type", "topology.kubernetes.io/region")  # as on 2026-12-30
        for _ in range(200):
            origins = {name: rng.choice(["vke", "karpenter"]) for name in survey_run.VKE_LABELS}
            node = self.node()
            node["metadata"]["labels"].update(dict.fromkeys(origins, "x"))
            node["metadata"]["managedFields"] = [
                {"manager": manager, "fieldsV1": {"f:metadata": {"f:labels": {"f:" + n: {} for n in names}}}} for manager, names in (
                    ("karp", ["karpenter.sh/registered", *(n for n, o in origins.items() if o == "karpenter")]),
                    ("vke", [n for n, o in origins.items() if o == "vke"]))]
            wrong = {n for n, o in origins.items() if o == "karpenter" and n not in first}
            out = io.StringIO()
            with mock.patch.object(survey_run.World, "look", lambda self, name: (None, node)), contextlib.redirect_stdout(out):
                self.assertEqual(survey_run.main(["labels", "np"]), 1 if wrong else 0)
            for name, origin in origins.items():
                self.assertIn(f"{name}=x  set by: {origin}", out.getvalue())
            said = " ".join(survey_run.differences(survey_run.measure(self.CLAIM, node)))
            for name in origins:
                self.assertEqual(f"label {name}:" in said, name in wrong)

    def test_the_report_names_what_was_predicted_wrongly(self):
        line = survey_run.measure(self.CLAIM, self.node(gpu_owner="karp"))
        self.assertEqual((line["registered_s"], line["ready_s"]), (180, 240))
        found = survey_run.differences(line)
        self.assertIn("label vke.vultr.com/gpu: VKE did not set it to false", found)
        self.assertFalse([f for f in found if "allocatable" in f])
        line["predicted"]["allocatable"].update({"cpu": "1900m", "memory": "2Gi", "nvidia.com/gpu": "1"})
        found = " ".join(survey_run.differences(line))
        for want in ("cpu: expected 1900m, has 1800m", "memory: expected only 2Gi of 3100Mi", "nvidia.com/gpu: expected 1, has none"):
            self.assertIn(want, found)

    def test_a_line_cut_short_costs_only_itself(self):
        results = survey_run.Results(self.file)
        results.add(plan="a", status="measured", cost=1)
        with open(self.file, "a", encoding="utf-8") as f:
            f.write('{"plan": "b", "sta')
        with contextlib.redirect_stderr(io.StringIO()):
            survey_run.Results(self.file).add(plan="c", status="measured", cost=2)
            self.assertEqual(sorted(survey_run.Results(self.file).last()), ["a", "c"])

    def test_nothing_starts_without_a_choice_of_plans_and_a_ceiling(self):
        for args in (["run", self.file, "--max-total", "5"], ["run", self.file, "--max-hourly", "1"]):
            with contextlib.redirect_stderr(io.StringIO()), self.assertRaises(SystemExit) as stopped, \
                    mock.patch.object(survey_run, "World") as world:
                survey_run.main(args)
            self.assertEqual(stopped.exception.code, 2)
            world.assert_not_called()

    def test_the_choice_stays_what_it_was_when_prices_change(self):
        args = mock.Mock(plans="", per_size=True, max_hourly=1.0)
        choose = survey_run.chooser(args, "waw")
        a, b, gpu = Survey.plan("a", cost=0.1), Survey.plan("b", cost=0.2), Survey.plan("g", "vdm", 0.1)
        self.assertEqual([p["id"] for p in choose([a, b, gpu])], ["a"])
        a["hourly_cost"] = 0.3
        self.assertEqual([p["id"] for p in choose([a, b, gpu])], ["a"])
        a["hourly_cost"] = 1.1
        self.assertEqual(choose([a, b, gpu]), [])


class Upgrade(unittest.TestCase):
    OLD, NEW = "v1.35.12+1", "v1.36.8+1"

    def cloud(self, version=NEW, status="active", pool="active", size=None, nodes=("a", "b")):
        return {"label": "karpenter-test-x", "version": version, "status": status, "node_pools": [
            {"id": "p1", "label": "system", "status": "active", "node_quantity": 1, "nodes": [{"id": "s", "status": "active"}]},
            {"id": "p2", "label": "vc2-x", "status": pool, "node_quantity": len(nodes) if size is None else size,
             "allow_forced_replacement": False, "labels": {pools.MANAGED: "shared"}, "nodes": [{"id": n, "status": "active"} for n in nodes]}]}

    def objects(self, version="v1.36.8", nodes=("s", "a", "b"), claims=("a", "b"), up=2, cordoned=()):
        ready = [{"type": "Ready", "status": "True"}]
        out = [{"kind": "Node", "metadata": {"name": "n-" + i}, "spec": {"providerID": "vultr://" + i, "unschedulable": i in cordoned},
                "status": {"conditions": ready, "nodeInfo": {"kubeletVersion": version}}} for i in nodes]
        out += [{"kind": "NodeClaim", "metadata": {"name": "c-" + i}, "status": {"providerID": "vultr://" + i}} for i in claims]
        return out + [
            {"kind": "Deployment", "metadata": {"name": "web"}, "spec": {"replicas": 2}, "status": {"readyReplicas": up}},
            {"kind": "Pod", "metadata": {"name": "web-1"}, "spec": {"nodeName": "n-a"}, "status": {"conditions": ready}},
            {"kind": "PodDisruptionBudget", "metadata": {"name": "web"}, "status": {"disruptionsAllowed": 1}}]

    def seen(self, at=0, cloud=None, objects=None):
        return json.loads(json.dumps({"at": at, "vke": upgrade.reduce_cluster(cloud or self.cloud()),
                                      "kube": upgrade.reduce_objects(objects or self.objects())}))

    def start(self, answers, version=NEW):
        """Runs `start` with these answers to GET and POST; returns its
        status, what it printed and the payloads it posted."""
        posted, out = [], io.StringIO()

        def call(method, path, payload=None):
            if method == "POST":
                posted.append((path, payload))
            answer = answers[path]
            if isinstance(answer, Exception):
                raise answer
            return answer

        with mock.patch.object(upgrade, "call", call), contextlib.redirect_stdout(out), contextlib.redirect_stderr(out):
            return upgrade.start(version, "karpenter-test-x"), out.getvalue(), posted

    def test_start_asks_once_for_the_version(self):
        status, text, posted = self.start({"": {"vke_cluster": self.cloud(self.OLD)}, "/available-upgrades": {"available_upgrades": [self.NEW]}, "/upgrades": {}})
        self.assertEqual((status, posted), (0, [("/upgrades", {"upgrade_version": self.NEW})]))
        self.assertIn("accepted", text)

    def test_start_refuses_another_cluster_a_version_not_offered_and_anything_not_active(self):
        offered = {"available_upgrades": [self.NEW]}
        for cluster, offers in ((dict(self.cloud(), label="karpenter-test-xy"), offered), (self.cloud(), {"available_upgrades": None}),
                                (self.cloud(status="pending"), offered), (self.cloud(pool="pending"), offered)):
            status, text, posted = self.start({"": {"vke_cluster": cluster}, "/available-upgrades": offers})
            self.assertEqual((status, posted), (1, []))
            self.assertIn("NOT STARTED", text)

    def test_start_tells_a_refusal_from_a_lost_answer_and_repeats_neither(self):
        refusal = urllib.error.HTTPError("u", 409, "x", {}, io.BytesIO(b"a budget is in the way"))
        broken = urllib.error.HTTPError("u", 502, "x", {}, io.BytesIO(b"bad gateway"))
        for error, words in ((refusal, "refused the upgrade with HTTP 409: a budget is in the way"), (TimeoutError("slow"), "NO CLEAR ANSWER"),
                             (broken, "NO CLEAR ANSWER (HTTP 502: bad gateway)"), (json.JSONDecodeError("cut short", "{", 1), "NO CLEAR ANSWER")):
            status, text, posted = self.start({"": {"vke_cluster": self.cloud(self.OLD)}, "/available-upgrades": {"available_upgrades": [self.NEW]}, "/upgrades": error})
            self.assertEqual((status, len(posted)), (1, 1))
            self.assertIn(words, text)

    def test_versions(self):
        self.assertTrue(upgrade.same_version("v1.36.8", "v1.36.8+1"))
        for other in ("v1.36.80", "v1.3.8", "v1.35.12", "", None, "new"):
            self.assertFalse(upgrade.same_version(other, "v1.36.8+1"))

    def test_nothing_is_left_only_when_everything_fits_together(self):
        self.assertEqual(upgrade.left_to_do(self.seen(), self.NEW), [])
        for words, seen in {
            "on v1.35.12+1": self.seen(cloud=self.cloud(self.OLD)),
            "upgrading": self.seen(cloud=self.cloud(status="upgrading")),
            "1 of 2 node(s)": self.seen(cloud=self.cloud(nodes=("a",), size=2)),
            "Node n-b has no instance": self.seen(cloud=self.cloud(nodes=("a",))),
            "NodeClaim c-b has no instance": self.seen(cloud=self.cloud(nodes=("a",))),
            "instance b has 0 Nodes": self.seen(objects=self.objects(nodes=("s", "a"))),
            "instance b has 0 NodeClaims": self.seen(objects=self.objects(claims=("a",))),
            "runs v1.35.12": self.seen(objects=self.objects("v1.35.12")),
            "cordoned": self.seen(objects=self.objects(cordoned=("a",))),
            "1 of 2 pods": self.seen(objects=self.objects(up=1)),
            "the cluster did not answer": dict(self.seen(), kube=None),
            "Vultr did not answer": dict(self.seen(), vke=None),
        }.items():
            self.assertIn(words, "\n".join(upgrade.left_to_do(seen, self.NEW)))

    def watch(self, looks, limit=1000, settle=100):
        """Runs `watch`; the last look is repeated for ever."""
        clock, looks, out = FakeTime(), list(looks), io.StringIO()
        with tempfile.TemporaryDirectory() as d, mock.patch.object(upgrade, "time", clock), \
                mock.patch.object(upgrade, "look", lambda: looks.pop(0) if len(looks) > 1 else looks[0]), \
                contextlib.redirect_stdout(out), contextlib.redirect_stderr(out):
            path = pathlib.Path(d) / "run.jsonl"
            status = upgrade.watch(path, self.NEW, limit, settle, 10)
            return status, clock.now, out.getvalue(), len(path.read_text().splitlines())

    def test_watch_waits_until_nothing_changes_any_more(self):
        before, done = self.seen(cloud=self.cloud(self.OLD)), self.seen()
        self.assertEqual(self.watch([before, before, done])[:2], (0, 120))
        # A node replaced once more, with everything in order at each look.
        again = self.seen(cloud=self.cloud(nodes=("a", "c")), objects=self.objects(nodes=("s", "a", "c"), claims=("a", "c")))
        self.assertEqual(self.watch([done] * 5 + [again])[:2], (0, 150))
        # A look without an answer is not taken for calm.
        self.assertEqual(self.watch([done] * 5 + [dict(done, kube=None), done])[:2], (0, 160))

    def test_watch_ends_at_its_limit_and_names_what_is_left(self):
        status, at, text, lines = self.watch([self.seen(objects=self.objects("v1.35.12"))])
        self.assertEqual((status, at, lines), (1, 1000, 101))
        self.assertIn("Node n-a runs v1.35.12", text)

    def test_the_report_tells_the_story_and_the_worst_of_it(self):
        out = io.StringIO()
        upgrade.report([
            self.seen(0, self.cloud(self.OLD), self.objects("v1.35.12")),
            dict(self.seen(10, self.cloud(self.OLD, nodes=("a", "b", "c"))), kube=None),
            dict(self.seen(40), kube=None),
            self.seen(50, self.cloud(nodes=("b", "c")), self.objects(nodes=("s", "b", "c"), claims=("b", "c"), up=1)),
            self.seen(60, self.cloud(nodes=("b", "c")), self.objects(nodes=("s", "b", "c"), claims=("b", "c"))),
        ], out)
        text = out.getvalue()
        for line in ("10  instance c in vc2-x: active", "10  the cluster does not answer", "50  the cluster answers again", "50  Node n-a: gone",
                     "50  Deployment web: 1 of 2 ready",
                     "0  pool vc2-x (p2): active size=2 allow_forced_replacement=False", "instances: 3 at first, 4 at most", "NodeClaims: 2 at first, 1 made since",
                     "Deployment web: at worst 1 of 2", "the cluster left 1 time(s) without an answer, the longest for 40 s",
                     "Vultr left 0 time(s)"):
            self.assertIn(line, text)
        self.assertNotIn("10  Node", text)  # no answer is not taken for nodes that went

    def test_the_worst_is_the_most_pods_missing_also_after_scaling(self):
        looks = [self.seen(at) for at in range(3)]
        for look, web in zip(looks, ([3, 3], [3, 4], [4, 4])):
            look["kube"]["deployments"]["web"] = web
        out = io.StringIO()
        upgrade.report(looks, out)
        self.assertIn("Deployment web: at worst 3 of 4", out.getvalue())

    def test_property_the_report_names_every_instance_and_never_fails(self):
        rng = random.Random(10)
        for _ in range(200):
            looks, ids = [], set()
            for at in range(rng.randint(0, 8)):
                nodes = rng.sample("abcdef", rng.randint(0, 5))
                look = self.seen(at, self.cloud(nodes=nodes), self.objects(nodes=nodes, claims=nodes, up=rng.randint(0, 2)))
                for who in ("vke", "kube"):
                    if rng.random() < 0.3:
                        look[who] = None
                ids |= set(nodes) if look["vke"] else set()
                looks.append(look)
            out = io.StringIO()
            upgrade.report(looks, out)
            for i in ids:
                self.assertIn(f"instance {i} in vc2-x", out.getvalue())
            for look in looks:
                upgrade.left_to_do(look, self.NEW)


class AlertsCheck(unittest.TestCase):
    RULES = "groups:\n  - name: example\n    rules:\n      - alert: One\n      - alert: Two\n"

    @staticmethod
    def page(*blocks):
        return "# Page\n\n" + "\n".join(f"Text.\n\n```yaml\n{b}```\n" for b in blocks)

    def test_the_rules_are_found_among_other_blocks(self):
        self.assertEqual(alerts.rules(self.page("scrape_configs: []\n", self.RULES, "a: b\n")), self.RULES)

    def test_a_page_with_no_rules_or_with_two_sets_is_refused(self):
        for blocks in ([], ["a: b\n"], [self.RULES, self.RULES]):
            with self.assertRaises(ValueError):
                alerts.rules(self.page(*blocks))

    def test_an_alert_without_a_test_is_named(self):
        self.assertEqual(alerts.untested(self.RULES, "- alertname: One\n"), ["Two"])
        self.assertEqual(alerts.untested(self.RULES, "- alertname: One\n  alertname: Two\n"), [])
        self.assertEqual(alerts.untested(self.RULES, "- {alertname: One, eval_time: 1m}\n- {alertname: Two, eval_time: 1m}\n"), [])

    def test_a_failure_of_promtool_fails_the_check(self):
        for codes, want, calls in (([0, 0], 0, 2), ([1], 1, 1), ([0, 1], 1, 2)):
            results = [mock.Mock(returncode=c) for c in codes]
            with mock.patch.object(alerts.subprocess, "run", side_effect=results) as run, \
                    mock.patch.dict(os.environ, {"PROMTOOL": "go run promtool"}):
                self.assertEqual(alerts.main(), want)
            self.assertEqual(run.call_count, calls)
            self.assertEqual(run.call_args_list[0].args[0][:5], ["go", "run", "promtool", "check", "rules"])


class PublishChart(unittest.TestCase):
    """hack/publish-chart.sh, with a helm that only notes how it was called."""

    def setUp(self):
        self.dir = pathlib.Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, self.dir)
        (self.dir / "hack").mkdir()
        shutil.copy(HACK / "publish-chart.sh", self.dir / "hack")
        self.chart = self.dir / "charts/karpenter-provider-vultr/Chart.yaml"
        self.chart.parent.mkdir(parents=True)
        self.calls = self.dir / "calls"
        helm = self.dir / "helm"
        helm.write_text('#!/usr/bin/env bash\necho "$*" >>"$CALLS"\nexit "${HELM_STATUS:-0}"\n')
        helm.chmod(0o755)

    def run_script(self, *args, version="0.1.0", app="0.1.0", **env):
        self.chart.write_text(f"apiVersion: v2\nname: x\nversion: {version}\nappVersion: {app}\n")
        self.calls.write_text("")
        done = subprocess.run([str(self.dir / "hack/publish-chart.sh"), *args], text=True, timeout=60, check=False,
                              stdout=subprocess.PIPE, stderr=subprocess.STDOUT, env={
                                  "PATH": "/usr/bin:/bin", "CALLS": str(self.calls), "HELM": f"{self.dir}/helm", **env})
        return done.returncode, done.stdout, self.calls.read_text()

    def test_publishes_the_version_of_the_tag(self):
        for version in ("0.1.0", "0.2.0-rc.1", "10.20.30", "1.0.0-0.x-y.01a"):
            status, text, calls = self.run_script("publish", f"v{version}", version=version, app=f'"{version}"')
            self.assertEqual(status, 0, text)
            package, push = calls.splitlines()
            self.assertTrue(package.startswith("package charts/karpenter-provider-vultr "), package)
            self.assertRegex(push, rf"^push .*/karpenter-provider-vultr-{re.escape(version)}\.tgz oci://ghcr\.io/kyleroot/charts$")

    def test_takes_another_registry_and_a_quoted_version(self):
        status, text, calls = self.run_script("publish", "v0.1.0", version='"0.1.0"', CHART_REGISTRY="oci://example.com/x")
        self.assertEqual(status, 0, text)
        self.assertTrue(calls.splitlines()[1].endswith("/karpenter-provider-vultr-0.1.0.tgz oci://example.com/x"), calls)

    def test_check_publishes_nothing(self):
        status, _, calls = self.run_script("check", "v0.1.0")
        self.assertEqual((status, calls), (0, ""))

    def test_refuses_any_tag_but_the_charts_version(self):
        rnd = random.Random(1)
        parts = lambda: ".".join(str(rnd.randrange(3)) for _ in range(3))
        for _ in range(40):
            tag, version, app = parts(), parts(), parts()
            status, text, calls = self.run_script("publish", f"v{tag}", version=version, app=app)
            self.assertEqual(status == 0, tag == version == app, text)
            self.assertEqual(bool(calls), status == 0)
        for tag in ("0.1.0", "v0.1", "v0.1.0+1", "v0.1.0 x", "", "main", "v0.1.0/x",
                    "v0.1.0-", "v0.1.0-alpha..1", "v0.1.0-01", "v0.1.0-a.", "v01.1.0"):
            status, _, calls = self.run_script("publish", tag, version=tag.removeprefix("v"), app=tag.removeprefix("v"))
            self.assertNotEqual((status, calls), (0, ""), tag)
            self.assertEqual(calls, "", tag)

    def test_a_failing_helm_fails(self):
        status, _, calls = self.run_script("publish", "v0.1.0", HELM_STATUS="1")
        self.assertNotEqual(status, 0)
        self.assertEqual(len(calls.splitlines()), 1)

    def test_wrong_use(self):
        for args in ((), ("publish",), ("push", "v0.1.0")):
            status, _, calls = self.run_script(*args)
            self.assertEqual((status, calls), (2, ""))


class Scenarios(unittest.TestCase):
    """What the scenarios in test/e2e have to have in common."""

    def test_only_the_nodepool_for_vke_pods_has_a_weight(self):
        # Its weight is what puts it before every scenario's NodePool.
        weighted = [str(f.relative_to(HACK.parent / "test/e2e")) for f in (HACK.parent / "test/e2e").glob("*/nodepool*.yaml")
                    if re.search(r"^  weight:", f.read_text(), re.M)]
        self.assertEqual(weighted, ["common/nodepool.yaml"])

    def test_no_pod_of_the_suite_can_use_the_nodepool_for_vke_pods(self):
        for file in sorted((HACK.parent / "test/e2e").glob("*/*.yaml")):
            # suite.sh runs the GPU scenario without that NodePool.
            if file.name.startswith("assert-") or file.parent.name == "gpu-scale-up-down":
                continue
            for doc in re.split(r"^---$", file.read_text(), flags=re.M):
                if re.search(r"^kind: (Deployment|StatefulSet|DaemonSet|Job|Pod)$", doc, re.M):
                    with self.subTest(file=str(file)):
                        self.assertRegex(doc, r"nodeSelector:\n(?: +\S.*\n)*? +karpenter\.sh/nodepool: e2e-(?!vke-pods)")

    def test_no_nodepool_takes_a_plan_with_one_cpu(self):
        # Or a node of one test is replaced by a cheaper one in another's.
        files = sorted((HACK.parent / "test/e2e").glob("*/nodepool*.yaml"))
        self.assertGreater(len(files), 20)
        for file in files:
            for doc in re.split(r"^---$", file.read_text(), flags=re.M):
                if not re.search(r"^kind: NodePool$", doc, re.M):
                    continue
                with self.subTest(file=str(file)):
                    more = re.search(r'instance-cpu\n +operator: (Gt\n +values: \["[1-9]\d*"\]|In\n +values: \["([2-9]|\d\d+)"\])', doc)
                    plans = re.search(r'instance-type\n +operator: In\n +values: \[([^\]]*)\]', doc)
                    self.assertTrue(more or plans, "neither instance-cpu nor instance-type is limited")
                    if plans:
                        self.assertNotIn("-1c-", plans.group(1))


if __name__ == "__main__":
    unittest.main()
