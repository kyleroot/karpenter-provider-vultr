#!/usr/bin/env python3
"""Save the controller's Prometheus metrics, and say what happened between
two saves. Used around a live run to record what the run cost in Vultr API
calls, how long node pools took, and how often VKE put a taint back.

  metrics.py save before.prom            # before the run
  metrics.py save after.prom             # after it
  metrics.py report after.prom --since before.prom

`save` reads METRICS_URL, by default http://127.0.0.1:8080/metrics, which is
where a controller run from a workstation serves them. For a controller in
the cluster, forward the port first:

  kubectl -n karpenter port-forward deploy/karpenter 8080:8080

`report --strict` exits with status 1 if any request to the Vultr API ended
in a server error or without a usable response, which should not happen in
a clean run.

Metric values hold no secrets, but keep the saved files out of the
repository all the same.
"""
import argparse
import os
import re
import sys
import urllib.request

PREFIX = "karpenter_vultr_"
SAMPLE = re.compile(r'^([a-zA-Z_:][a-zA-Z0-9_:]*)(?:\{(.*)\})?\s+(\S+)(?:\s+\d+)?$')
LABEL = re.compile(r'([a-zA-Z_][a-zA-Z0-9_]*)="((?:[^"\\]|\\.)*)"')


def parse(text):
    """Return {(name, ((label, value), ...)): float} for a metrics page."""
    out = {}
    for line in text.splitlines():
        line = line.strip()
        if not line or line.startswith("#"):
            continue
        m = SAMPLE.match(line)
        if not m:
            continue
        name, labels, value = m.groups()
        try:
            number = float(value)
        except ValueError:
            continue
        out[(name, tuple(sorted(LABEL.findall(labels or ""))))] = number
    return out


def load(path):
    with open(path, encoding="utf-8") as f:
        return parse(f.read())


def series(samples, name):
    """Yield (labels as dict, value) for every series of a metric."""
    for (n, labels), value in sorted(samples.items()):
        if n == name:
            yield dict(labels), value


def total(samples, name, **want):
    return sum(v for labels, v in series(samples, name)
               if all(labels.get(k) == x for k, x in want.items()))


def delta(after, before):
    """Counters and histograms as the change since `before`. A series that is
    smaller than it was means the controller restarted; it is taken whole."""
    out = {}
    for key, value in after.items():
        was = before.get(key, 0.0)
        out[key] = value - was if value >= was else value
    return out


def quantile(samples, name, q, **want):
    """Upper bound of the histogram bucket holding quantile q, or None."""
    buckets = sorted((float(labels["le"].replace("+Inf", "inf")), v)
                     for labels, v in series(samples, name + "_bucket")
                     if all(labels.get(k) == x for k, x in want.items()))
    if not buckets or buckets[-1][1] <= 0:
        return None
    rank = q * buckets[-1][1]
    for bound, count in buckets:
        if count >= rank:
            return bound
    return buckets[-1][0]


def seconds(value):
    if value is None:
        return "-"
    if value == float("inf"):
        return "over the last bucket"
    return f"{value:g} s"


def report(now, changed, out=sys.stdout):
    """Print the report. `now` holds gauges as they stand; `changed` holds
    counters and histograms over the period. Returns the reasons a strict
    run should fail."""
    problems = []
    p = lambda *a: print(*a, file=out)

    p("Vultr API requests (one per attempt)")
    operations = sorted({labels["operation"] for labels, _ in series(changed, PREFIX + "api_requests_total")})
    if not operations:
        p("  none recorded")
    for op in operations:
        by_status = {labels["status"]: v for labels, v in series(changed, PREFIX + "api_requests_total")
                     if labels["operation"] == op and v > 0}
        if not by_status:
            continue
        count = total(changed, PREFIX + "api_request_duration_seconds_count", operation=op)
        mean = total(changed, PREFIX + "api_request_duration_seconds_sum", operation=op) / count if count else None
        statuses = ", ".join(f"{s}: {int(n)}" for s, n in sorted(by_status.items()))
        p(f"  {op:<22} {statuses}")
        p(f"  {'':<22} mean {seconds(round(mean, 3) if mean is not None else None)},"
          f" 95% within {seconds(quantile(changed, PREFIX + 'api_request_duration_seconds', 0.95, operation=op))},"
          f" retries {int(total(changed, PREFIX + 'api_retries_total', operation=op))}")
        for status, n in sorted(by_status.items()):
            if status == "error" or status.startswith("5"):
                problems.append(f"{int(n)} {op} request(s) ended with status {status}")
    p(f"  total {int(total(changed, PREFIX + 'api_requests_total'))},"
      f" retries {int(total(changed, PREFIX + 'api_retries_total'))},"
      f" rate limited (429) {int(total(changed, PREFIX + 'api_requests_total', status='429'))}")

    p("\nNode pools")
    name = PREFIX + "node_pool_node_wait_duration_seconds"
    waits = total(changed, name + "_count")
    if waits:
        p(f"  {int(waits)} NodeClaim(s) got a node: mean {seconds(round(total(changed, name + '_sum') / waits, 1))}"
          f" after asking, half within {seconds(quantile(changed, name, 0.5))},"
          f" all within {seconds(quantile(changed, name, 1.0))}")
    else:
        p("  no NodeClaim got a node")
    pools = ", ".join(f"{labels['status']}: {int(v)}" for labels, v in series(now, PREFIX + "node_pools"))
    p(f"  managed pools now: {pools or 'not yet counted'}")
    p(f"  longest that a pool or node is not active: {seconds(total(now, PREFIX + 'node_pool_oldest_pending_seconds'))}")
    p(f"  longest refusal to delete a pool or node: {seconds(total(now, PREFIX + 'node_pool_oldest_refused_deletion_seconds'))}")
    collected = int(total(changed, PREFIX + "node_pools_garbage_collected_total"))
    p(f"  garbage collected: {collected}")

    p("\nNodes")
    p(f"  unregistered taints removed after VKE put them back:"
      f" {int(total(changed, PREFIX + 'node_unregistered_taints_removed_total'))}")

    p("\nCatalogue")
    p(f"  plans offered: {int(total(now, PREFIX + 'catalogue_plans'))},"
      f" available now: {int(total(now, PREFIX + 'catalogue_plans_available'))}")

    p("\nKarpenter core")
    for title, metric in (("NodeClaims created", "karpenter_nodeclaims_created_total"),
                          ("NodeClaims terminated", "karpenter_nodeclaims_terminated_total"),
                          ("NodeClaims disrupted", "karpenter_nodeclaims_disrupted_total"),
                          ("cloud provider errors", "karpenter_cloudprovider_errors_total")):
        p(f"  {title}: {int(total(changed, metric))}")
    for labels, v in series(changed, "karpenter_cloudprovider_errors_total"):
        if v > 0:
            p(f"    {labels.get('method', '?')}: {labels.get('error', '?')}: {int(v)}")
    return problems


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = parser.add_subparsers(dest="command", required=True)
    save = sub.add_parser("save", help="fetch the metrics page and write it to a file")
    save.add_argument("file")
    rep = sub.add_parser("report", help="summarise a saved page, optionally since an earlier one")
    rep.add_argument("file")
    rep.add_argument("--since", help="an earlier save; counters are reported as the change since it")
    rep.add_argument("--strict", action="store_true", help="exit 1 if a request ended in a server error or without a response")
    args = parser.parse_args()

    if args.command == "save":
        url = os.environ.get("METRICS_URL", "http://127.0.0.1:8080/metrics")
        try:
            with urllib.request.urlopen(url, timeout=30) as resp:
                text = resp.read().decode("utf-8")
        except OSError as err:
            sys.exit(f"could not read {url}: {err}")
        if PREFIX not in text:
            sys.exit(f"{url} answered, but with no {PREFIX}* metrics: is this the provider's controller?")
        with open(args.file, "w", encoding="utf-8") as f:
            f.write(text)
        print(f"saved {len(parse(text))} series to {args.file}")
        return

    now = load(args.file)
    changed = delta(now, load(args.since)) if args.since else now
    problems = report(now, changed)
    if problems:
        print("\nNot expected in a clean run:")
        for problem in problems:
            print("  " + problem)
        if args.strict:
            sys.exit(1)


if __name__ == "__main__":
    main()
