#!/usr/bin/env python3
"""Print the VKE version to create a test cluster with.

Vultr retires VKE versions every few weeks, so a version written into a
script goes stale. This asks the API what is offered now.

  vke-version.py            the newest version offered
  vke-version.py v1.36      the newest patch of that minor
  vke-version.py v1.36.8+1  that version, if it is still offered

The list of versions is public: no API key is needed or sent.

Exit status: 0 with the version on standard output, 1 if nothing offered
matches (the versions that are offered go to standard error).
"""
import json
import re
import sys
import urllib.request

URL = "https://api.vultr.com/v2/kubernetes/versions"
VERSION = re.compile(r"^v?(\d+)\.(\d+)(?:\.(\d+))?(?:\+(\d+))?$")


def key(version):
    """Sort key for a version such as v1.36.8+1; None if it is not one."""
    m = VERSION.match(version.strip())
    if not m or m.group(3) is None:
        return None
    return tuple(int(g or 0) for g in m.groups())


def pick(offered, wanted=""):
    """Return the version from `offered` that `wanted` asks for, or None.

    `wanted` is empty (the newest of all), a minor such as v1.36 (its newest
    patch) or a full version (itself, if offered)."""
    valid = [v for v in offered if key(v) is not None]
    wanted = wanted.strip()
    if not wanted:
        return max(valid, key=key, default=None)
    m = VERSION.match(wanted)
    if not m:
        return None
    if m.group(3) is not None:
        want = wanted if wanted.startswith("v") else "v" + wanted
        return want if want in valid else None
    minor = (int(m.group(1)), int(m.group(2)))
    return max((v for v in valid if key(v)[:2] == minor), key=key, default=None)


def main():
    if len(sys.argv) > 2 or (len(sys.argv) == 2 and sys.argv[1] in ("-h", "--help")):
        print(__doc__)
        return 0 if len(sys.argv) == 2 else 2
    wanted = sys.argv[1] if len(sys.argv) == 2 else ""
    req = urllib.request.Request(URL, headers={"User-Agent": "karpenter-provider-vultr-e2e"})
    try:
        with urllib.request.urlopen(req, timeout=60) as resp:
            offered = json.load(resp).get("versions", [])
    except (OSError, ValueError) as err:
        print(f"could not read {URL}: {err}", file=sys.stderr)
        return 1
    version = pick(offered, wanted)
    if version is None:
        print(f"VKE does not offer {wanted or 'any version'}; it offers: {', '.join(offered) or 'nothing'}", file=sys.stderr)
        return 1
    print(version)
    return 0


if __name__ == "__main__":
    sys.exit(main())
