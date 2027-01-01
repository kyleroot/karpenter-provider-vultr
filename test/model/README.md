# A model of the shared node pools

`SharedPools.tla` describes in [TLA+](https://lamport.azurewebsites.net/tla/tla.html) how the provider hands out and removes the nodes of shared node pools. TLC, the program that checks it, tries every order of events within small bounds. It is for faults of order: two calls that overlap, an answer that is lost, a controller that stops halfway.

`Listings.tla` is a second model, for the opposite case: calls do not overlap, but what VKE lists is not what a pool has. A size or a node is listed late, VKE replaces an instance, a node stays `pending` for ever or never comes.

They check the design, not the Go code. A fault they find is checked against the code, and becomes a Go test. Nor does it say how VKE behaves: Karpenter and VKE may do anything the model allows, at any time, and what it does not allow is listed as an assumption at the top of each file.

Nothing in the build or in CI needs them. Run them by hand when `launch.go`, `remove.go`, `pool.go` or `look` in `vke.go` changes the order or the conditions of what it does, and change the models in the same pull request.

## Running it

It needs Java and `tla2tools.jar` from the [TLA+ releases](https://github.com/tlaplus/tlaplus/releases) (1.8.0 was used). In this directory:

```sh
java -XX:+UseParallelGC -jar tla2tools.jar -workers auto -noGenerateSpecTE -metadir "$(mktemp -d)" -config plan.cfg SharedPools.tla
```

`settles.cfg` and `settles-unclear.cfg` go with `Settles.tla`, and those that begin with `listings-` with `Listings.tla`.

| Configuration | What it asks | Expected |
|---|---|---|
| `overlap` | `look` as it was before 2026-12-30 | A node with two NodeClaims. Fixed; `look_test.go` has the Go tests. |
| `late` | The code before `LeaveAlone`, when VKE carries out a request after its error | A node in use goes ([#77](https://github.com/kyleroot/karpenter-provider-vultr/issues/77)). Fixed; `late_test.go` has the Go tests. |
| `takeover` | The code before `LeaveAlone`, when the last write of a stopped controller lands after the next one has started | A node with two NodeClaims. Fixed; also in `late_test.go`. |
| `plan` | A launch that changes to another plan, with two calls at once for one NodeClaim | No error |
| `unclear` | Late requests and a late write | No error |
| `settles` | One failure and one takeover: does everything settle in the end? | No error |
| `settles-unclear` | The same with late requests and a late write | No error |
| `listings-replaced` | VKE replaces an instance, and the controller starts again | No error |
| `listings-late` | Sizes and nodes are listed late, a node may never come, and the controller starts again | No error |
| `listings-pending` | A node stays `pending` for ever, and the controller starts again | No error |
| `listings-recycled-late` | VKE recycles a node and lists its replacement late | A NodeClaim is given the node that is about to go. Accepted, see below. |
| `listings-settles` | One node is replaced, stays `pending` or never comes, and the controller starts again: does everything settle in the end? | No error |

"No error" holds for the bounds in the configuration and under the assumptions, and for nothing else.

`plan` and `unclear` have one NodeClaim, so that they end within a minute; `late` and `settles-unclear` take some minutes. One NodeClaim never makes a pool grow, so larger runs were made on 2026-12-30 with two NodeClaims, two pools, three nodes unless it says otherwise, and one fault or takeover:

| Larger run | Result |
|---|---|
| Before `LeaveAlone`, one takeover, nothing late | No error; complete, 71 million states |
| Before `LeaveAlone`, one fault, nothing late | No error in 148 million states; stopped after 50 minutes, close to the end |
| With `LeaveAlone`, one fault, late requests | No error in 152 million states; stopped after 50 minutes |
| With `LeaveAlone`, one takeover, late requests and writes | No error in 145 million states; stopped after 50 minutes |
| With `LeaveAlone` and only two nodes, one fault, late requests | No error in 194 million states; stopped after 50 minutes |
| With `LeaveAlone` and only two nodes, one takeover, late requests and writes | No error in 180 million states; stopped after 50 minutes |

A run that was stopped has tried every order up to some length, and not the longer ones.

## What the second model showed

Checked on 2026-12-30. It found nothing that takes a node from a NodeClaim, gives one node to two, shrinks a pool or leaves something behind for ever. Three things cost something, and were left as they are:

- **A recycled node whose replacement is listed late** looks like any other node. If it is free, a NodeClaim may be given it, and Karpenter replaces that NodeClaim when the node goes. It takes a recycling and a late listing at once, or two recyclings in the seconds between a look and VKE's answer to a resize. VKE listed new nodes at once on 2026-12-26; a recycling has not been observed yet.
- **VKE is slower than the provider waits**: a node is listed after more than 4 minutes, or becomes active after more than 15. The provider has given it up by then, and Karpenter has asked for another. The spare node is garbage collected.
- **A recycled node is deleted while sizes are listed late**: a pool may be asked for the size it already has. That changes nothing, and the launch tries again.

Since 2026-12-31 a plan is avoided for a while after a node of it did not come (`undelivered.go`). That is not in the model. It only leaves out requests to VKE, or puts them off for a limited time, and Karpenter may delete a NodeClaim at any time in the model already.

The assumption behind "no error" is B1 in `Listings.tla`: VKE has reported a change by the time the provider stops waiting for it. Without it (`Patient = FALSE`) only the second point came up, in smaller runs and in the last one below.

Larger runs, with all that can go wrong unless it says otherwise. They check only that one node goes to one NodeClaim, that a used node stays and that no pool shrinks.

| Larger run | Result |
|---|---|
| Two NodeClaims, three pools, five nodes; one thing goes wrong, late listings | No error; complete, 1.7 million states |
| The same, asking whether everything settles in the end | No error; complete, 1.7 million states |
| Two NodeClaims, four pools, six nodes; two things go wrong and a restart, nothing late | No error; complete, 2.8 million states |
| Three NodeClaims, three pools, five nodes; one instance is replaced, late listings | No error in 30 million states; stopped after 15 minutes |
| Two NodeClaims, three pools, five nodes; two instances are replaced, late listings and a restart | No error in 31 million states; stopped after 15 minutes |
| Two NodeClaims, three pools, five nodes; one thing goes wrong, late listings, and VKE is slower than the provider waits | No error in 5 million states; stopped after 15 minutes |

The three that were stopped ran before the last corrections to the model, and were not repeated.

## How it maps to the code

The files are in `pkg/providers/instance/vke/`.

| Step | Code |
|---|---|
| `CreateStart` | `Create`, `enter` |
| `LockLaunch`, `LockPool` | `lockLaunch`; `lock` in `release` and `Collect` |
| `ListPools`, `ListNodes`, `ListClaims`, `Merge` | `look`: the listing of pools, `launchesNow` with the two lists of `Snapshot`, and the part under `mu`, with `remember` and `settle` |
| `Reconsider` | `reconsider`, after its look |
| `Serve`, `Served` | `serve` with `assign` and `provide`, up to the request to VKE and after its answer |
| `Refused` | `provide`, when VKE refuses to grow a pool: the next pool, or a new one |
| `CreateReturn` | The end of `Create`: `result`, unlock, `leave` |
| `DeleteStart`, `DeleteLooked` | `Delete` up to `release` |
| `GCStart`, `GCLooked` | Garbage collection's `Reconcile`, with `Machines` |
| `Remove`, `Removed` | `release`, `removeNode`, `Collect` and `deletePool`, up to the request and after its answer |
| `ExpectLapses` | `settle`, after `settleTime` |
| `RefusalLapses` | `room`, after `refusedGrowth` |
| `Settles` | `untouched`, after `LeaveAlone` |

| Variable | Code |
|---|---|
| `launch` | `Provider.launches`; `gen` stands for the identity of a `*launch` |
| `tried`, `expect` | The fields of `poolMemory` |
| `refused` | The pools whose `poolMemory` has a `refusedAt` that still counts |
| `unsettled` | `Provider.unclear`; and `startedAt` with `poolMemory.created` |
| `lock` | `Provider.locks` |
| `view` | The `view` that `look` returns, and the local variables of a call |
| `claim`, `registered`, `pool` | NodeClaims, Nodes and VKE's node pools |
| `coreHas`, `oldWrites` | What `Create` returned and Karpenter has not recorded yet, by this controller and by one that has stopped |
| `req`, `resp`, `late` | A request to VKE, its answer, and requests that may still take effect |

For `Listings.tla`:

| Step | Code |
|---|---|
| `Settle`, in every `Look` | `remember` and `settle` |
| `Room` | `room` |
| `Launch`, `Launched` | `serve` with `assign` and `provide`, up to the request to VKE and after its answer |
| `Delete`, `Release`, `Removed` | `Delete`, `release`, `removeNode` and `deletePool` |
| `GC`, `CollectNext`, `Collect` | Garbage collection's `Reconcile`, with `Machines` and `Collect` |

| Variable | Code |
|---|---|
| `mem` | `Provider.memory`: the fields of `poolMemory`. `crowded` and `short` stand for `crowdedSince` and `shortSince`, `recent` for the times in `tried`, and `hold` for `startedAt` with `created`. |
| `stuck` | The nodes for which `stuck` is true, from `Provider.pendingSince` |
| `orphans` | `Controller.orphanSince` |
| `pool` | VKE's node pools: `size` and `nodes` are what it lists, and the rest is what it does not say |

The Go counterparts are `TestNodesMatchNodeClaims` (late listings, replaced and recycled nodes) and `TestNodesThatStayPendingOrNeverCome`.
