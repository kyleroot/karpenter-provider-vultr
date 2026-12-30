# A model of the shared node pools

`SharedPools.tla` describes in [TLA+](https://lamport.azurewebsites.net/tla/tla.html) how the provider hands out and removes the nodes of shared node pools. TLC, the program that checks it, tries every order of events within small bounds. It is for faults of order: two calls that overlap, an answer that is lost, a controller that stops halfway.

It checks the design, not the Go code. A fault it finds is checked against the code, and becomes a Go test. Nor does it say how VKE behaves: Karpenter and VKE may do anything the model allows, at any time, and what it does not allow is listed as an assumption at the top of the file.

Nothing in the build or in CI needs it. Run it by hand when `launch.go`, `remove.go`, `pool.go` or `look` in `vke.go` changes the order or the conditions of what it does, and change the model in the same pull request.

## Running it

It needs Java and `tla2tools.jar` from the [TLA+ releases](https://github.com/tlaplus/tlaplus/releases) (1.8.0 was used). In this directory:

```sh
java -XX:+UseParallelGC -jar tla2tools.jar -workers auto -noGenerateSpecTE -metadir "$(mktemp -d)" -config plan.cfg SharedPools.tla
```

`settles.cfg` and `settles-unclear.cfg` go with `Settles.tla`.

| Configuration | What it asks | Expected |
|---|---|---|
| `overlap` | `look` as it was before 2026-12-30 | A node with two NodeClaims. Fixed; `look_test.go` has the Go tests. |
| `late` | The code before `LeaveAlone`, when VKE carries out a request after its error | A node in use goes ([#77](https://github.com/kyleroot/karpenter-provider-vultr/issues/77)). Fixed; `late_test.go` has the Go tests. |
| `takeover` | The code before `LeaveAlone`, when the last write of a stopped controller lands after the next one has started | A node with two NodeClaims. Fixed; also in `late_test.go`. |
| `plan` | A launch that changes to another plan, with two calls at once for one NodeClaim | No error |
| `unclear` | Late requests and a late write | No error |
| `settles` | One failure and one takeover: does everything settle in the end? | No error |
| `settles-unclear` | The same with late requests and a late write | No error |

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
