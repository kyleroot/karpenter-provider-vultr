# karpenter-provider-vultr

A [Karpenter](https://karpenter.sh) cloud provider for [Vultr Kubernetes Engine](https://www.vultr.com/kubernetes/) (VKE).

Karpenter watches for pods that cannot be scheduled, launches nodes sized for them, and removes or replaces nodes as demand changes. This provider lets it do that on VKE, choosing a Vultr plan for each node from the whole catalogue, by price.

This is a community project. It is not affiliated with or endorsed by Vultr.

## Status

**Early development, not ready for production.**

- On 2026-11-30 it launched, consolidated and removed nodes on a real VKE cluster (Kubernetes v1.36), with the controller run from a workstation.
- On 2026-12-30 the whole live test suite ran for the first time, on VKE v1.36.8 with the Helm chart installed in the cluster: 17 of 22 scenarios passed, and one more when it was run again. The other four are [still open](https://github.com/kyleroot/karpenter-provider-vultr/issues/20), one of them for a [fault in the provider](https://github.com/kyleroot/karpenter-provider-vultr/issues/82) that has been fixed since and not yet been tried on a real cluster.
- Since 2026-12-26 nodes of the same kind share a node pool. That run was its first on a real cluster.
- There is no release yet. Test images of `main` are public, and the Helm chart is installed from a clone. See [Installation](docs/installation.md).
- The `VultrNodeClass` API is `v1alpha1` and may change.
- What has to hold before a first alpha release, and before beta, is set out in [Release stages](policies/releases.md).

Open work is in the [issues](https://github.com/kyleroot/karpenter-provider-vultr/issues).

## How it works

VKE accepts workers only through node pools, and a pool has one plan. The provider scales up the pool of the plan a node needs, and creates a pool only when there is none it can use:

1. Karpenter finds pods that fit nowhere and decides what node would hold them.
2. The provider picks the cheapest Vultr plan in stock that fits, and adds a node to its VKE node pool of that plan, or creates the pool.
3. VKE boots the node and joins it to the cluster.
4. When Karpenter no longer needs the node, the provider deletes that node, and the pool with its last node.

Pools you create yourself are never touched: Karpenter only manages pools carrying its own label.

Compared with the VKE cluster autoscaler, which grows and shrinks pools whose plan you fixed in advance, Karpenter chooses the node size per workload, takes price into account, and replaces nodes with cheaper ones as load changes. [The comparison page](docs/comparison.md) has the details and the trade-offs.

## Quick look

```yaml
apiVersion: karpenter.ksroot.com/v1alpha1
kind: VultrNodeClass
metadata:
  name: default
spec: {}
---
apiVersion: karpenter.sh/v1
kind: NodePool
metadata:
  name: default
spec:
  template:
    spec:
      nodeClassRef:
        group: karpenter.ksroot.com
        kind: VultrNodeClass
        name: default
      requirements:
        - key: karpenter.sh/capacity-type
          operator: In
          values: ["on-demand"]
        - key: karpenter.ksroot.com/instance-family
          operator: In
          values: ["vc2", "vhp"]
  limits:
    cpu: "64"
```

## Documentation

The documentation site is at **<https://kyleroot.github.io/karpenter-provider-vultr/>**. The same pages are in [`docs/`](docs/):

| | |
|---|---|
| [Installation](docs/installation.md) | Prerequisites, the chart, a first NodePool, scaling up and down, removing everything |
| [Architecture](docs/architecture.md) | How a pending pod becomes a VKE node |
| [Resources](docs/resources.md) | `VultrNodeClass`, NodePools on Vultr, labels, the node pools Karpenter creates |
| [Guides](docs/guides/_index.md) | Common setups: a first NodePool, cost bounds, dedicated and tainted nodes |
| [Operations](docs/operations.md) | Upgrades, cleanup, cost, troubleshooting, known limits |
| [Monitoring](docs/monitoring.md) | Collecting metrics, the metrics the provider adds, example alerts |
| [Compatibility](docs/compatibility.md) | Kubernetes and Karpenter versions |
| [Comparison](docs/comparison.md) | The VKE cluster autoscaler and other Karpenter providers |
| [Development](docs/development.md) | Building, how the project is tested, running against a real cluster |
| [Design notes](docs/design.md) | The original design and the live test results |

Karpenter's own concepts (NodePools, scheduling, disruption) are documented at [karpenter.sh](https://karpenter.sh/docs/).

## Related projects

- [kubernetes-sigs/karpenter](https://github.com/kubernetes-sigs/karpenter): Karpenter's core, which this project builds on.
- [aws/karpenter-provider-aws](https://github.com/aws/karpenter-provider-aws): the original provider, and home of the Karpenter documentation.
- [Azure/karpenter-provider-azure](https://github.com/Azure/karpenter-provider-azure): AKS.
- [linode/karpenter-provider-linode](https://github.com/linode/karpenter-provider-linode): LKE, also through node pools.
- [Karpenter Provider for OCI](https://docs.oracle.com/en-us/iaas/Content/ContEng/Tasks/conteng-kpo.htm): Oracle's OKE.
- [kubernetes-sigs/karpenter-provider-cluster-api](https://github.com/kubernetes-sigs/karpenter-provider-cluster-api): Cluster API.
- [no-inspi/karpenter-scaleway](https://github.com/no-inspi/karpenter-scaleway) and [nikmmd/karpenter-doks](https://github.com/nikmmd/karpenter-doks): Scaleway and DigitalOcean, which create a node pool per node.
- [exoscale/karpenter-provider-exoscale](https://github.com/exoscale/karpenter-provider-exoscale): Exoscale.
- [crob1140/karpenter-provider-vultr](https://github.com/crob1140/karpenter-provider-vultr): an earlier, independent provider for self-managed clusters on Vultr.

## Development

Requires Go 1.26.12 or later.

```sh
make build   # controller binary in bin/
make test    # unit, property and integration tests
make fuzz    # fuzz the input parsers
make vuln    # known vulnerabilities, with govulncheck
```

Tests run against an in-memory fake of the Vultr API, so no Vultr account is needed. Property-based tests are part of the project's standard: see [Development](docs/development.md).

[CONTRIBUTING.md](CONTRIBUTING.md) says how to send a change. What a change needs (tests, security and dependencies, compatibility, and the rules for the documentation site) is set out in full in [`policies/`](policies/README.md). Report a suspected vulnerability as [SECURITY.md](SECURITY.md) says.

## Acknowledgements

The Helm chart is adapted from the reference chart in [kubernetes-sigs/karpenter](https://github.com/kubernetes-sigs/karpenter) (Apache-2.0) and bundles that project's CRDs.

## Licence

Apache-2.0. See [LICENSE](LICENSE). Copyright is held by the project's authors, listed in [AUTHORS](AUTHORS). [NOTICE](NOTICE) has the notices of the work this project adapts.
