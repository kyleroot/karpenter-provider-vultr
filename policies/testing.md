# Testing

The layers, and what each covers today, are described in [Development](../docs/development.md#how-the-project-is-tested). This policy says which of them a change needs.

## What every change needs

Use each layer for what it is best at.

- **Unit tests, for every change in behaviour.** Concrete examples, edge cases, error paths, and payloads recorded from the real Vultr API. Cover every branch a change introduces. A regression test for a bug goes here, or as a minimised entry in a fuzz corpus.
- **Property tests with [rapid](https://pgregory.net/rapid), for every new feature.** Not only examples: state the rule that must hold for any input (ordering, monotonicity, clamping, round trips, equivalence of sets or maps, idempotency). Use a state-machine property whenever code coordinates retries, crashes, delays or partial failures against the fake Vultr API.
- **The model of the shared pools, when their order of events changes.** [`test/model`](../test/model/README.md) checks in TLA+ what happens when launches, removals, takeovers and lost answers overlap, and when VKE lists a pool late or wrong. When a change to `pkg/providers/instance/vke` alters the order or the conditions of these steps, change the model with it and run it by hand; it is not part of CI. A fault it finds gets a Go test.
- **Fuzz tests with Go's native fuzzing, for every parser or boundary.** Add a `Fuzz*` target whenever new code parses or validates data from outside: HTTP responses and headers, JSON, string fields of a CRD, environment variables, id and quantity formats. Add it to `make fuzz`, and fuzz the real function, not a copy of it. Keep minimised crashing inputs under `testdata/fuzz/`.
- **Integration specs, for anything that touches Karpenter core.** Add a spec under `test/integration/` when changing how the provider meets core's scheduler, consolidation, drift, expiry, limits or garbage collection.
- **The chart on a local cluster, for a change to the chart, the image or start-up.** `make chart-test` installs the chart beside a fake Vultr API and checks that the controller runs with the permissions the chart gives it. CI runs it on every change. When the controller starts to use another Vultr endpoint, `test/chart/fakevultr` learns it in the same change; until then the fake refuses it. It launches no node and proves nothing about VKE.
- **Alert rule tests, for a change to the example alerts.** The rules stand only in [Monitoring](../docs/monitoring.md#example-alerts); `make alerts-check` takes them from there and runs `test/alerts/tests.yaml` on them with `promtool`. Every alert has a case where it fires and one where it does not.
- **Live scenarios, for what only VKE can show.** Add a [Chainsaw](https://kyverno.github.io/chainsaw/) scenario under `test/e2e/` for anything the fake API cannot prove: a real node joining, taints and labels on VKE nodes, CSI volumes, `userData`, a pool changed behind Karpenter's back, the timing of deletion. Every scenario passes `make e2e-lint` before it is merged, and follows the rules in [the suite's README](../test/e2e/README.md).

Before sending a change: `make verify` and `make test` pass. CI also runs `make fuzz`, `make chart-test`, `make alerts-check`, `make e2e-lint` and `make vuln`.

## The fake Vultr API

Development and every test below the live suite run against `pkg/fake`, so they need no Vultr account and cost nothing.

When the real API turns out to behave differently from the fake, the fake is corrected and the difference becomes a test, in the same change that handles it in the provider.

Scripts in `hack/` that act on a real account or cluster cannot be tried without spending money, so their logic has tests in `hack/tests`, against a fake of the API they call.

## A fault found live

A fault found on a real cluster is not fixed only where it was found. It gets a test in the lowest layer that can show it (a unit or property test, or an integration spec) so that it cannot return unnoticed between live runs.

## Runs against a real cluster

A live run spends money and can leave things behind that keep billing.

- **Each run needs the owner's agreement beforehand**, for that run. An earlier agreement does not carry over. The `e2e` workflow starts only by hand for the same reason.
- **Lint first.** `make verify`, `make test` and `make e2e-lint` pass before anything is created.
- **Use the throwaway cluster** from `hack/test-cluster` or `hack/e2e/up.sh`, and an API key for an account kept for testing where possible.
- **Keep credentials out of the repository**: the API key in the environment only, Terraform state and the kubeconfig outside the checkout.
- **Every test NodePool has a CPU limit**, so that a broken test cannot launch without bound.
- **Always tear down**, also after a failure, with `hack/e2e/down.sh`; then list the account's clusters, instances, volumes and load balancers and confirm none remain. If something cannot be removed, say so at once and record it.
- **Save the controller's metrics** before and after the run with `hack/e2e/metrics.py`, and keep its report with the result: it shows what the run did on Vultr's side that the scenarios do not assert on.
- **Follow [the live test plan](../test/e2e/PLAN.md)**, which lists the scenarios, the observations made by hand and their order. A new thing to check on a real cluster goes into the plan, not only onto an issue.
- **Record the result** in the plan, [the design notes](../docs/design.md) and in the suite's README: the date, the VKE version and region, what passed, what failed and why. A scenario that has not passed is said not to have passed.
