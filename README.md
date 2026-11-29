# karpenter-provider-vultr

A [Karpenter](https://karpenter.sh) cloud provider for [Vultr Kubernetes Engine](https://www.vultr.com/kubernetes/) (VKE).

**Status: early development, not yet run against a real cluster. Launching, finding and deleting nodes through VKE node pools is implemented and tested against an in-memory fake of the Vultr API only. The NodeClass controller, garbage collection of leaked pools and the Helm chart are still to come.**

This is a community project. It is not affiliated with or endorsed by Vultr.

## What it will do

Karpenter watches for pods that cannot be scheduled and launches nodes sized for them, then consolidates and replaces nodes as demand changes. This provider teaches Karpenter how to do that on VKE:

- It picks a Vultr plan for each new node from the full catalogue, using the prices the Vultr API publishes.
- It creates one VKE node pool per node, with the chosen plan, and lets VKE join the node to the cluster.
- It deletes the pool when Karpenter removes the node.

VKE only accepts workers through node pools, so the provider works through them and does not create instances directly.

## Design

See [docs/design.md](docs/design.md) for the design, milestones and open risks.

## Development

Requires Go 1.26.10 or later.

- `make generate` regenerates the CRD and deepcopy code.
- `make build` builds the controller into `bin/`.
- `make test` runs the unit and property tests.
- `make fuzz` fuzzes the plans decoder for 30 seconds.

## Licence

Apache-2.0. See [LICENSE](LICENSE).
