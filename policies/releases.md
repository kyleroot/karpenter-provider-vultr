# Release stages

What "alpha" and "beta" mean for this project, and what has to hold before a release is called either. There is no release yet.

| Stage | What it tells a user |
|---|---|
| Alpha | It works in our own live tests and can be installed without a clone. Anything may change between releases. Not for a cluster you care about. |
| Beta | Safe to try on a cluster you care about, and upgrades won't break you. |

The maintainer decides when a stage is reached. The evidence is written down first, with its date, in [the live test plan](../test/e2e/PLAN.md) or [the design notes](../docs/design.md). No command checks this policy.

A **clean run** is one run of the live suite in which S01 to S22 all pass on a single commit. A scenario that fails and passes when it is run again does not count, and neither does a run of some of the scenarios. There is one exception, for beta only: while private nodes are [experimental](#what-does-not-hold-beta-up), a run in which only S16 fails is clean.

## The first alpha release, v0.1.0

1. **One clean run**, S16 included.
2. **The chart and the image are published**, so that nobody has to install from a clone.

The open issues are in the milestone [v0.1.0 (alpha)](https://github.com/kyleroot/karpenter-provider-vultr/milestone/1).

## Making a release

A release is a git tag, `v` and the version, on a commit of `main` whose checks are green. The maintainer makes it, or says to.

1. `version` and `appVersion` in `charts/karpenter-provider-vultr/Chart.yaml` are the new version, in a pull request like any other.
2. Tag the merged commit. The `image` workflow publishes the image, and after it the chart, to `oci://ghcr.io/kyleroot/charts/karpenter-provider-vultr`. It publishes neither if the tag is not the chart's version (`hack/publish-chart.sh`). It does not check that CI passed; look first.
3. Install from what was published as [Installation](../docs/installation.md#from-a-release) says, without a clone and without a login. GitHub makes a new package private (its documentation, read 2026-12-31), so after the first release the maintainer has to make the chart's package public once.
4. A published version is never changed: a mistake is fixed with the next version, not by moving the tag.

## Beta

All of these are required:

1. **Proven more than once.** Three clean runs, in at least two regions, and between them on every Kubernetes minor version that VKE offers when beta is declared. [Compatibility](../docs/compatibility.md) lists them. At least one of the three has the controller running with two replicas, as the chart installs it by default.
2. **No known way to lose a node in use, or to leave one billing.**
   - How late VKE may carry out a request after answering it with an error ([#77](https://github.com/kyleroot/karpenter-provider-vultr/issues/77)) has been measured, or the limits of the protection against it are documented for users in [Operations](../docs/operations.md).
   - A node pool that is stuck never blocks launches elsewhere. One that VKE refuses to delete ([#18](https://github.com/kyleroot/karpenter-provider-vultr/issues/18)) is reported to the user, and the documentation says how to have it removed.
3. **It lasts.** Two weeks on one cluster with ordinary workloads, with no leaked node and no repair by hand.
4. **Upgrades work.** An upgrade of the provider, a rollback, and an upgrade of the cluster's Kubernetes version ([#10](https://github.com/kyleroot/karpenter-provider-vultr/issues/10)) have each been tested live with Karpenter's nodes in place.
5. **A stable API.** `VultrNodeClass` is `v1beta1`, existing `v1alpha1` objects are converted, and [Compatibility and API stability](compatibility-and-api-stability.md) has a rule for deprecation.
6. **The limits are known.** What happens at the limits on node pools in a cluster, on nodes in a pool and on the account's instances has been tested ([#15](https://github.com/kyleroot/karpenter-provider-vultr/issues/15)), and the controller has run on a real cluster with an API key limited to that cluster ([#53](https://github.com/kyleroot/karpenter-provider-vultr/issues/53)).

One more is a goal and not a requirement, because it depends on other people: **at least one outside user has installed the provider from the documentation alone.**

The open issues are in the milestone [Beta](https://github.com/kyleroot/karpenter-provider-vultr/milestone/2).

## What does not hold beta up

GPU nodes, bare metal, NodeOverlay and private nodes (`vpcOnly`). Any of them that is in a beta release without having been proven is marked **experimental**: its documentation says so, and the promise of beta does not cover it. Bare metal is not offered at all today, and beta does not wait for it.
