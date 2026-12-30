# Compatibility and API stability

[Compatibility](../docs/compatibility.md) states what is supported today. This policy says how that page, and the project's interfaces, are kept honest.

## Karpenter core

- The provider is built on one pinned release of `sigs.k8s.io/karpenter`. NodePools, NodeClaims, scheduling and disruption are core's; the provider does not patch or fork them.
- A bump of core, also a patch release, is made with the whole suite green, and is recorded in [Compatibility](../docs/compatibility.md) and in `CLAUDE.md`.
- Changes coming in core that affect the provider are tracked in [Upstream watch](../docs/upstream-watch.md), which says when it was last reviewed and against which release. It is reviewed again at each bump of a minor version.
- Core's CRDs are bundled in the chart; `make verify` fails if they are out of step with the pinned release.

## Kubernetes

- CI runs the integration suite against a local API server of every Kubernetes minor version VKE offers. When VKE adds or retires a version, the matrix in `.github/workflows/ci.yml` and the table in [Compatibility](../docs/compatibility.md) change together.
- The table keeps two things apart: **tested live**, on a real VKE cluster, with the versions named; and **integration suite only**. A version is not called supported on the strength of the second alone.

## Statements about VKE

Much of what the provider relies on was learned by observing VKE, not from its documentation, and may change without notice.

- A statement about VKE's behaviour says **when** it was observed and **on what** (the version and region, and the plans where they matter).
- A value that was measured, such as the kubelet's reservations, is called measured.
- When a later run contradicts an earlier one, both are kept, with their dates, and the code follows the later.
- "Not yet tested" is said plainly, and means only that.
- Vultr and VKE are described accurately and courteously. The project is not affiliated with Vultr, and its documentation says so.

## The project's own interfaces

`VultrNodeClass` is `v1alpha1`: fields may change or be removed between releases, without a conversion path, until `v1beta1`. That licence is used sparingly. `v1beta1` is one of the [criteria for beta](releases.md#beta). These are the interfaces users depend on:

| Interface | Where it is defined |
|---|---|
| The `VultrNodeClass` fields and status | `pkg/apis/v1alpha1`, [Resources](../docs/resources.md) |
| Labels on nodes and on node pools (`karpenter.ksroot.com/*`) | `pkg/apis/v1alpha1/labels.go`, `pkg/providers/instance/vke` |
| The provider id format, `vultr://<instance id>` | `pkg/providers/instance` |
| Environment variables | `pkg/operator/options`, [Development](../docs/development.md#environment-variables) |
| The chart's `vultr.*` values | `charts/karpenter-provider-vultr/values.yaml`, [Installation](../docs/installation.md#settings) |
| Drift reasons and event reasons | `pkg/cloudprovider`, `pkg/controllers` |
| The names and labels of the `karpenter_vultr_*` metrics | `pkg/metrics`, [Monitoring](../docs/monitoring.md) |

A change to any of them:

1. is stated in the commit message as a change of interface, saying what a user must do;
2. updates the documentation page named above in the same commit;
3. keeps existing nodes working where that is possible. Pool labels in particular are how Karpenter finds what it created: a renamed or removed label must not orphan pools that already exist, and a new label must be optional on pools created before it.

Once releases are published, each such change is also listed in the release notes.

## Out of scope, by decision

Raw instances on self-managed clusters, spot capacity, zones and ARM are not supported, because VKE or Vultr does not offer them or the project has chosen not to. [Architecture](../docs/architecture.md#what-vultr-does-not-have) says why. They are not presented as planned.
