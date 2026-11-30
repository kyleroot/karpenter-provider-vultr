# karpenter-provider-vultr

A [Karpenter](https://karpenter.sh) cloud provider for [Vultr Kubernetes Engine](https://www.vultr.com/kubernetes/) (VKE).

**Status: early development, not yet run against a real cluster. Launching, finding and deleting nodes through VKE node pools, NodeClass validation, garbage collection of leaked pools and catalogue refresh are implemented, and tested against an in-memory fake of the Vultr API only. There is a Helm chart, but no published container image or release.**

This is a community project. It is not affiliated with or endorsed by Vultr.

## What it will do

Karpenter watches for pods that cannot be scheduled and launches nodes sized for them, then consolidates and replaces nodes as demand changes. This provider teaches Karpenter how to do that on VKE:

- It picks a Vultr plan for each new node from the full catalogue, using the prices the Vultr API publishes.
- It creates one VKE node pool per node, with the chosen plan, and lets VKE join the node to the cluster.
- It deletes the pool when Karpenter removes the node.

VKE only accepts workers through node pools, so the provider works through them and does not create instances directly.

## Documentation

- [docs/install.md](docs/install.md): installing, settings, labels and known limits.
- [docs/design.md](docs/design.md): the design, milestones and open risks.
- [examples/default.yaml](examples/default.yaml): a minimal VultrNodeClass and NodePool.

The Helm chart in `charts/karpenter-provider-vultr` is adapted from the reference chart in [kubernetes-sigs/karpenter](https://github.com/kubernetes-sigs/karpenter) (Apache-2.0), and bundles that project's CRDs.

## Development

Requires Go 1.26.10 or later.

- `make generate` regenerates the CRD and deepcopy code.
- `make build` builds the controller into `bin/`.
- `make test` runs the unit, property and integration tests. The integration suite runs Karpenter's scheduler against the provider with a local test API server, which is downloaded on first use.
- `make test-unit` runs only the tests that need no API server.
- `make fuzz` fuzzes the plans decoder for 30 seconds.

## Licence

Apache-2.0. See [LICENSE](LICENSE).
