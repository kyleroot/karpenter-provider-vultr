#!/usr/bin/env python3
"""List Vultr plans that could be VKE nodes, and what launching each of them
once would cost. IT CREATES NOTHING, and needs no API key: the plan list and
the stock of each region are public.

  survey.py --region lhr                     the provider's default families
  survey.py --region lhr --families vdm,vcg  the GPU plans
  survey.py --region lhr --per-size          the cheapest plan of each family
                                             and number of vCPUs
  survey.py --region lhr --max-hourly 0.5    leave out what costs more
  survey.py --region ewr --plans A,B --max-total 2
                                             these plans only, and fail if one
                                             cannot be launched or the total
                                             is above 2 dollars
  survey.py --regions                        how many of the plans each region
                                             has in stock

Costs assume that a node is billed for every hour it has started (--hours,
one by default). A plan that is out of stock is listed, and not counted.

Exit status: 0, or 1 if a plan given with --plans cannot be launched or the
total is above --max-total, 2 if Vultr could not be asked or on wrong usage.
"""
import argparse
import json
import sys
import time
import urllib.request

API = "https://api.vultr.com/v2"
DEFAULT_FAMILIES = "vc2,vhf,vhp,voc"


def get(path, urlopen=urllib.request.urlopen):
    request = urllib.request.Request(API + path, headers={"User-Agent": "karpenter-provider-vultr-e2e"})
    with urlopen(request, timeout=60) as response:
        return json.load(response)


def eligible(plan):
    """The provider's own rule for a plan (Eligible in pkg/providers/instancetype),
    but for its family and region."""
    return (plan.get("vcpu_count", 0) >= 1 and plan.get("ram", 0) >= 2048 and plan.get("disk", 0) > 0
            and plan.get("deploy_ondemand") is True and plan.get("storage_type") == "local_storage"
            and plan.get("hourly_cost", 0) > 0)


def price(plan, region):
    there = (plan.get("location_cost") or {}).get(region) or {}
    return there.get("hourly_cost") or plan["hourly_cost"]


def choose(plans, region, families=(), names=(), per_size=False, max_hourly=None):
    """The plans asked for, cheapest first."""
    chosen = [p for p in plans if eligible(p) and (p["id"] in names if names else p["type"] in families)]
    if max_hourly is not None:
        chosen = [p for p in chosen if price(p, region) <= max_hourly]
    chosen.sort(key=lambda p: (price(p, region), p["id"]))
    if per_size:
        first = {}
        for p in chosen:
            first.setdefault((p["type"], p["vcpu_count"]), p)
        chosen = list(first.values())
    return chosen


def report(chosen, stock, region, hours):
    """Print the plans and the sums; return the total for those in stock."""
    families, total = {}, 0.0
    for p in chosen:
        cost, there = price(p, region) * hours, p["id"] in stock
        row = families.setdefault(p["type"], [0, 0.0, 0])
        if there:
            row[0] += 1
            row[1] += cost
            total += cost
        else:
            row[2] += 1
        print(f"  {p['id']:<34} {p['vcpu_count']:>4} vCPU {p['ram'] / 1024:>7.0f} GB  ${price(p, region):>7.3f}/h"
              f"{'' if there else '  OUT OF STOCK: not tested'}")
    print(f"\n{'family':<8} {'plans':>5} {'cost':>9}  out of stock")
    for family, (count, cost, missing) in sorted(families.items()):
        print(f"{family:<8} {count:>5} {'$%.2f' % cost:>9}  {missing}")
    print(f"{'total':<8} {sum(f[0] for f in families.values()):>5} {'$%.2f' % total:>9}"
          f"  in {region}, each node billed for {hours} hour(s)")
    return total


def main(argv=None, fetch=get, sleep=time.sleep):
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--region", default="ewr")
    parser.add_argument("--regions", action="store_true")
    parser.add_argument("--families", default=DEFAULT_FAMILIES)
    parser.add_argument("--plans", default="")
    parser.add_argument("--per-size", action="store_true")
    parser.add_argument("--max-hourly", type=float)
    parser.add_argument("--max-total", type=float)
    parser.add_argument("--hours", type=int, default=1)
    args = parser.parse_args(argv)
    names = [n for n in args.plans.split(",") if n]
    try:
        plans = fetch("/plans?per_page=500")["plans"]
        chosen = choose(plans, args.region, args.families.split(","), names, args.per_size, args.max_hourly)
        if args.regions:
            for region in sorted(r["id"] for r in fetch("/regions?per_page=500")["regions"] if "kubernetes" in r.get("options", [])):
                sleep(1)
                stock = set(fetch(f"/regions/{region}/availability").get("available_plans") or [])
                print(f"{region}  {sum(p['id'] in stock for p in chosen)} of {len(chosen)}")
            return 0
        stock = set(fetch(f"/regions/{args.region}/availability").get("available_plans") or [])
    except (OSError, ValueError, KeyError) as err:
        print(f"could not read Vultr's plans: {err}", file=sys.stderr)
        return 2
    total = report(chosen, stock, args.region, args.hours)
    status = 0
    for name in names:
        if name not in stock or name not in [p["id"] for p in chosen]:
            print(f"{name} cannot be launched in {args.region} now", file=sys.stderr)
            status = 1
    if args.max_total is not None and total > args.max_total:
        print(f"${total:.2f} is above the limit of ${args.max_total:.2f}", file=sys.stderr)
        status = 1
    return status


if __name__ == "__main__":
    sys.exit(main())
