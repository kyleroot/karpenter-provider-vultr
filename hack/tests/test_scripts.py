#!/usr/bin/env python3
"""Tests for the scripts in hack/, none of which can be tried for real
without a cluster that costs money. Run with `make test-scripts`."""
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
orphan = load("orphan_pool", "e2e/orphan-pool.py")
record = load("record", "e2e/record.py")
image = load("image_exists", "e2e/image-exists.py")
survey = load("survey", "e2e/survey.py")
alerts = load("alerts_check", "alerts-check.py")


class FakeVultr:
    """The part of the Vultr API the cleanup script uses, with VKE's rule
    that neither a pending node pool nor its cluster can be deleted."""

    def __init__(self, clusters):
        # {cluster id: {"label": ..., "pools": {pool id: {"status": ..., "nodes": n}}}}
        self.clusters = clusters
        self.calls = []

    def _pools(self, cid):
        return [{"id": pid, "label": pid, "plan": "vc2-2c-4gb", "status": p["status"],
                 "nodes": [{"id": f"{pid}-node{i}", "status": p["status"]} for i in range(p["nodes"])]}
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

    def list(self, path, key):
        return self.call("GET", path)[1].get(key, [])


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
            if len(lists) > 1:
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
  *" output "*) echo cluster-1; exit 0 ;;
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
esac
exit 0
"""

    def setUp(self):
        self.dir = pathlib.Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, self.dir)
        self.state = self.dir / "state"
        self.state.mkdir()
        for name in ("up.sh", "down.sh", "gpu.sh"):
            self.write(f"hack/e2e/{name}", (HACK / "e2e" / name).read_text())
        self.write("bin/terraform", "#!/usr/bin/env bash\n" + self.TERRAFORM)
        self.write("bin/kubectl", "#!/usr/bin/env bash\n" + self.KUBECTL)
        self.write("bin/helm", '#!/usr/bin/env bash\necho "helm $*" >>"$CALLS"\n')
        self.write("bin/git", "#!/usr/bin/env bash\necho 0123456789abcdef0123456789abcdef01234567\n")
        self.write("hack/e2e/image-exists.py", '#!/usr/bin/env bash\necho "image $*" >>"$CALLS"\nexit "${IMAGE_STATUS:-0}"\n')
        self.write("hack/vke-version.py", "#!/usr/bin/env bash\necho v1.36.8+1\n")
        self.write("hack/e2e/pools.py", '#!/usr/bin/env bash\necho "pools $*" >>"$CALLS"\necho "POOLS $VKE_CLUSTER_ID"\nexit "${POOLS_STATUS:-0}"\n')
        self.write("hack/e2e/survey.py", '#!/usr/bin/env bash\necho "survey $*" >>"$CALLS"\nexit "${SURVEY_STATUS:-0}"\n')
        self.write("bin/make", '#!/usr/bin/env bash\necho "make $*" >>"$CALLS"\nexit "${MAKE_STATUS:-0}"\n')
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


if __name__ == "__main__":
    unittest.main()
