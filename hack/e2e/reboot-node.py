#!/usr/bin/env python3
"""Reboot the Vultr instance behind a node, and wait until the node has come
back: its boot id has changed and it is Ready again. Used by the end-to-end
test of what a reboot does to a node's taints.

  reboot-node.py <node name>

Reads VULTR_API_KEY from the environment and uses kubectl with the current
KUBECONFIG. Only a node that Karpenter manages is rebooted.
"""
import argparse
import json
import os
import subprocess
import sys
import time
import urllib.error
import urllib.request

PREFIX = "vultr://"
MANAGED = "karpenter.ksroot.com/managed"


def instance_id(provider_id):
    """The Vultr instance id in a node's provider id, or None."""
    if not provider_id.startswith(PREFIX):
        return None
    rest = provider_id[len(PREFIX):]
    return rest if rest and "/" not in rest and " " not in rest else None


def state(node):
    """What matters about a node: (boot id, whether it is Ready)."""
    ready = any(c.get("type") == "Ready" and c.get("status") == "True"
                for c in node.get("status", {}).get("conditions", []))
    return node.get("status", {}).get("nodeInfo", {}).get("bootID", ""), ready


def came_back(before_boot_id, node):
    boot_id, ready = state(node)
    return bool(boot_id) and boot_id != before_boot_id and ready


def get_node(name):
    out = subprocess.run(["kubectl", "get", "node", name, "-o", "json"], check=True, capture_output=True, text=True)
    return json.loads(out.stdout)


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("node")
    parser.add_argument("--wait", type=int, default=600, help="seconds to wait for the node to come back (default 600)")
    args = parser.parse_args()
    key = os.environ.get("VULTR_API_KEY", "").strip()
    if not key:
        sys.exit("VULTR_API_KEY must be set")

    node = get_node(args.node)
    if node["metadata"].get("labels", {}).get(MANAGED) not in ("shared", "true"):
        sys.exit(f"{args.node} is not a node Karpenter manages; not rebooting it")
    iid = instance_id(node.get("spec", {}).get("providerID", ""))
    if iid is None:
        sys.exit(f"{args.node} has no Vultr provider id")
    before, _ = state(node)

    req = urllib.request.Request(f"https://api.vultr.com/v2/instances/{iid}/reboot", method="POST", headers={
        "Authorization": "Bearer " + key, "User-Agent": "karpenter-provider-vultr-e2e"})
    try:
        with urllib.request.urlopen(req, timeout=60) as resp:
            print(f"asked Vultr to reboot instance {iid} of {args.node}: HTTP {resp.status}")
    except urllib.error.HTTPError as err:
        sys.exit(f"rebooting instance {iid}: HTTP {err.code}: {err.read().decode(errors='replace')[:300]}")

    started = time.time()
    while time.time() - started < args.wait:
        time.sleep(5)
        try:
            if came_back(before, get_node(args.node)):
                print(f"{args.node} is Ready again with a new boot id after {int(time.time() - started)} s")
                return 0
        except subprocess.CalledProcessError:
            pass  # the API server may not answer for the node for a moment
    print(f"{args.node} did not come back within {args.wait} s", file=sys.stderr)
    return 1


if __name__ == "__main__":
    sys.exit(main())
