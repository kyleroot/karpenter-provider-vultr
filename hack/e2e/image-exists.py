#!/usr/bin/env python3
"""Check that a controller image can be pulled from GitHub's container
registry, before a cluster that costs money is created to run it.

  image-exists.py ghcr.io/kyleroot/karpenter-provider-vultr:sha-1234567

Reads GHCR_USERNAME and GHCR_TOKEN from the environment if they are set,
which only a private image needs. Exit status: 0 if the image is there, 1 if not.
"""
import base64
import json
import os
import sys
import urllib.error
import urllib.parse
import urllib.request

HOST = "ghcr.io"
ACCEPT = ", ".join(("application/vnd.oci.image.index.v1+json", "application/vnd.oci.image.manifest.v1+json",
                    "application/vnd.docker.distribution.manifest.list.v2+json",
                    "application/vnd.docker.distribution.manifest.v2+json"))


def split(image):
    """(repository, tag) of a ghcr.io image, or None if it is not one."""
    host, _, rest = image.partition("/")
    repository, _, tag = rest.rpartition(":")
    return (repository, tag) if host == HOST and repository and tag and "/" not in tag else None


def problem(image, username="", token="", urlopen=urllib.request.urlopen):
    """Why the image cannot be pulled, or None if it can."""
    parts = split(image)
    if parts is None:
        return f"{image} is not of the form {HOST}/<owner>/<name>:<tag>"
    repository, tag = parts
    headers = {}
    if token:
        headers["Authorization"] = "Basic " + base64.b64encode(f"{username}:{token}".encode()).decode()
    query = urllib.parse.urlencode({"service": HOST, "scope": f"repository:{repository}:pull"})
    try:
        with urlopen(urllib.request.Request(f"https://{HOST}/token?{query}", headers=headers), timeout=30) as resp:
            bearer = json.load(resp).get("token", "")
        request = urllib.request.Request(f"https://{HOST}/v2/{repository}/manifests/{tag}", method="HEAD",
                                         headers={"Authorization": "Bearer " + bearer, "Accept": ACCEPT})
        with urlopen(request, timeout=30):
            return None
    except urllib.error.HTTPError as err:
        hint = "" if token else "; a private image needs GHCR_USERNAME and GHCR_TOKEN"
        return f"{image}: HTTP {err.code}{hint}"
    except (OSError, ValueError) as err:
        return f"{image}: {err}"


def main():
    if len(sys.argv) != 2:
        print(__doc__)
        return 2
    why = problem(sys.argv[1], os.environ.get("GHCR_USERNAME", ""), os.environ.get("GHCR_TOKEN", ""))
    if why:
        print(f"cannot pull {why}", file=sys.stderr)
        return 1
    print(f"{sys.argv[1]} can be pulled")
    return 0


if __name__ == "__main__":
    sys.exit(main())
