# Live test plan

Everything that is to be checked on a real VKE cluster, in one place: the scenarios in this folder, and the observations that are made by hand. A run works through this file from top to bottom, and its results are written back into it.

A live run spends money and needs the owner's agreement each time. The rules are in [the testing policy](../../policies/testing.md#runs-against-a-real-cluster); how to run the suite is in [the README](README.md).

**Last run: 2026-12-22**, VKE v1.36.8 in `ewr`, controller run from a workstation. Results are in the tables below and in [the design notes](../../docs/design.md).

Result words used here: **passed** (Chainsaw reported it passed), **ran through** (its steps were seen to succeed, but the run was stopped before Chainsaw reported), **not passed**, **not yet run**.

## Before the run

1. The owner has agreed to this run.
2. The account is empty: `hack/cleanup-account.py` lists nothing. (A cluster left from an earlier run, waiting on Vultr support, is noted in the run's record.)
3. `make verify`, `make test` and `make e2e-lint` pass on the commit under test. Note the commit.
4. Decide the path: the controller on a workstation (see [Development](../../docs/development.md#running-against-a-real-cluster)), or the chart through `hack/e2e/up.sh`, which needs a published or pullable image ([#13](https://github.com/kyleroot/karpenter-provider-vultr/issues/13)).
5. Save the controller's metrics as soon as it is up: `hack/e2e/metrics.py save <state dir>/before.prom`.

## Order

| Step | What | Why in this order |
|---|---|---|
| 1 | `make e2e E2E_SELECTOR=smoke=true` (S01) | Ten minutes that show whether anything works at all |
| 2 | `make e2e` (S01 to S17) | The whole suite, three scenarios at a time |
| 3 | The observations marked "during the suite" (O01 to O04, O17 to O19) | They read what the suite left behind, and cost nothing more |
| 4 | The observations that need their own setup (O05 to O12, O20 to O26), as far as agreed for this run | Each says what it costs |
| 5 | `hack/e2e/metrics.py save` and `report`; then `hack/e2e/down.sh`; then `hack/cleanup-account.py` lists nothing | Teardown is part of the test (T01 to T03) |
| 6 | Write the results into this file, the README's status line and the design notes | |

## Scenarios

Run by `make e2e`. Each is a folder here; the README's table says what each verifies.

| Id | Scenario | Last result | Notes |
|---|---|---|---|
| S01 | `baseline-scale-up-down` | not passed (2026-12-22) | Not run to the end. Its scale-up was seen working by hand. |
| S02 | `scheduling-node-selector` | passed (2026-12-22) | |
| S03 | `scheduling-taints-tolerations` | passed (2026-12-22) | |
| S04 | `scheduling-instance-size` | passed (2026-12-22) | |
| S05 | `scheduling-ephemeral-storage` | passed (2026-12-22) | |
| S06 | `scheduling-capacity-type-warning` | ran through (2026-12-22) | Corrected after its first failure: events about cluster-scoped objects are in the `default` namespace. |
| S07 | `storage-block-volume` | passed (2026-12-22) | |
| S08 | `consolidation-empty-node` | passed (2026-12-22) | |
| S09 | `consolidation-replace-node` | passed (2026-12-22) | |
| S10 | `drift-nodeclass` | passed (2026-12-22) | |
| S11 | `drift-nodepool-template` | not passed (2026-12-22) | Corrected (a template label may not use the provider's domain); the rerun was stopped before it finished. See O01. |
| S12 | `drift-pool-altered` | ran through (2026-12-22) | Corrected: the pool update call is `PATCH`. Its node was seen replaced. |
| S13 | `lifecycle-rapid-delete-pending` | passed (2026-12-22) | |
| S14 | `lifecycle-nodeclass-finalizer` | ran through (2026-12-22) | |
| S15 | `scheduling-vke-labels` | not yet run | New 2026-12-23. Checks the declared values of VKE's own labels on a `vhf` node ([#19](https://github.com/kyleroot/karpenter-provider-vultr/issues/19)). |
| S16 | `scheduling-vpc-only` | not yet run | New 2026-12-23. Whether a `vpcOnly` node joins at all has not been tried. Its last step records labels and does not judge them: see O02. |
| S17 | `lifecycle-node-reboot` | not yet run | New 2026-12-23. Its output says whether VKE put the taints back after a reboot: see O03. |

The nine that passed ran against a build from before several later changes (the wording fix for "pool not active", the taint repair, stuck-pool reporting, the metrics, the extra labels). One clean run of all seventeen on one commit is wanted before a release.

## Observations

Checks that are read off by a person, because the answer is not known in advance or is a measurement. Commands are given as they are expected to work; those not yet tried say so.

### During the suite

| Id | Question | How | Last answer |
|---|---|---|---|
| O01 | While `drift-nodepool-template` replaced its node on 2026-12-22, the NodePool briefly had two new NodeClaims (a `vc2-2c-2gb`, and 45 seconds later a `vc2-1c-2gb`). Why? | During S11: `kubectl get nodeclaims -l karpenter.sh/nodepool=e2e-drift-template -w`, and the controller's log for that NodePool. Look for a replacement that was abandoned for a cheaper one. | Seen once, not explained ([#20](https://github.com/kyleroot/karpenter-provider-vultr/issues/20)) |
| O02 | What does VKE set for `vke.vultr.com/private-only-node` on a `vpcOnly` node, and which Calico DaemonSet runs there? | The output of S16's last step. If the label has a steady value, declare it in `pkg/cloudprovider` and say so in [Resources](../../docs/resources.md). | Not yet observed |
| O03 | Does VKE put a pool's taints back after a reboot, as it does 13 to 40 seconds after a node first joins? | The output of S17: "unregistered taint seen in the three minutes after the reboot". Compare with `karpenter_vultr_node_unregistered_taints_removed_total` in the metrics report. | Not yet observed |
| O04 | What did the run cost in API calls, and how long did pools take? | The report from `hack/e2e/metrics.py`: requests by operation and status, retries, 429s, the wait for a pool's node, taints removed. Put the figures in the design notes; they replace the hand timings there. Any 5xx or `error` status is a finding. | Not yet collected ([#35](https://github.com/kyleroot/karpenter-provider-vultr/issues/35)) |
| O17 | How far is Karpenter's estimate of a node's allocatable resources from what the node reports? The kubelet's reservations were measured on plans up to 4 GB only (2026-11-30). | For each plan the suite launched: `kubectl get nodes -l karpenter.ksroot.com/managed=true -o custom-columns=NAME:.metadata.name,TYPE:.metadata.labels.node\.kubernetes\.io/instance-type,CPU:.status.allocatable.cpu,MEM:.status.allocatable.memory,DISK:.status.allocatable.ephemeral-storage,PODS:.status.allocatable.pods`, against the NodeClaim's `.status.allocatable`. An estimate above the real figure is a fault. S09 launches a larger plan. | Measured on small plans only |
| O18 | Does a pod that only just fits its plan run? On 2026-12-22 one did not, because kube-proxy's share had been left out of the sizing. | After the suite: no pod of a scenario stayed Pending on a node Karpenter launched for it, and no NodePool launched a second node for one pod (the metrics report's NodeClaims created, against the scenarios' expected count). A scenario with a deliberately tight fit is still to be written (P04). | Fault fixed 2026-12-22; no scenario has confirmed the fix |
| O19 | Is anything left that the suite did not make, and is the system pool as it was? | Before teardown: `hack/e2e/pools.py --list` shows no managed pool once the scenarios have cleaned up, and the system pool still has its one node and `auto_scaler=false`. | Clean on 2026-11-30; one stuck pool on 2026-12-22 |

### Needing their own setup

| Id | Question | How | Cost | Last answer |
|---|---|---|---|---|
| O05 | Does the suite pass with the chart installed in the cluster, including the chart's RBAC for the node controller? | Run the whole plan through `hack/e2e/up.sh` instead of a workstation controller. | The same suite again; needs an image ([#13](https://github.com/kyleroot/karpenter-provider-vultr/issues/13)) | Never run |
| O06 | Does a Prometheus scrape the controller through the chart's ServiceMonitor, and through the plain scrape job in [Monitoring](../../docs/monitoring.md)? | With O05: install a Prometheus Operator, set `serviceMonitor.enabled=true`, and query `karpenter_vultr_api_requests_total`. Not yet tried; expect to adjust the page. | One more small workload on the system node | Never run ([#35](https://github.com/kyleroot/karpenter-provider-vultr/issues/35)) |
| O07 | Does a block storage volume survive its pod moving to a replacement node? Do the PersistentVolumes carry node affinity? | Extend S07: after the pod runs, write a file, change the NodePool template so the node drifts, and read the file on the new node. `kubectl get pv -o yaml` shows any node affinity. To be written as a scenario once the behaviour is known. | One extra node for a few minutes | Not yet observed ([#15](https://github.com/kyleroot/karpenter-provider-vultr/issues/15), [#16](https://github.com/kyleroot/karpenter-provider-vultr/issues/16)) |
| O08 | Does VKE replace a node that stays NotReady inside a pool, and what does Karpenter then see? | Halt a Karpenter node's instance (`POST /v2/instances/{id}/halt`) and watch the pool's `nodes` and the NodeClaim for thirty minutes. Not yet tried. | One node for half an hour | Not yet observed ([#15](https://github.com/kyleroot/karpenter-provider-vultr/issues/15)) |
| O09 | Does VKE's own cluster autoscaler leave pools with `auto_scaler=false` alone in every case? | With pending pods that no NodePool accepts, watch for thirty minutes that no pool's `node_quantity` changes: `hack/e2e/pools.py --list`, and the Vultr console for the system pool. | None beyond the cluster | Not yet observed ([#15](https://github.com/kyleroot/karpenter-provider-vultr/issues/15)) |
| O10 | VKE's system pods without node selectors (`calico-typha`, `snapshot-controller`, `irsa-webhook`) land on Karpenter's nodes and turn "remove an empty node" into "replace it". How often, and is a mitigation worth documenting? | After S08: `kubectl get pods -A -o wide` on the nodes that were replaced and not removed. | None | Seen on 2026-11-30, not measured ([#15](https://github.com/kyleroot/karpenter-provider-vultr/issues/15)) |
| O11 | How long do nodes of different plan families take to become Ready? On 2026-11-30: 2m37s (`vhf-1c-2gb`), 3m53s (`vc2-1c-2gb`), 7m16s (`vhp-2c-4gb-amd`), three samples on a cluster minutes old. | From the suite's NodeClaims: `kubectl get nodeclaims -o custom-columns=NAME:.metadata.name,TYPE:.metadata.labels.node\.kubernetes\.io/instance-type,CREATED:.metadata.creationTimestamp` against each node's Ready transition time, and O04's node-wait figures. S15 adds a `vhf` sample. | None | Three samples ([#15](https://github.com/kyleroot/karpenter-provider-vultr/issues/15)) |
| O12 | Does the suite pass on each Kubernetes minor VKE offers? | Repeat step 2 with `E2E_KUBERNETES=v1.35` and `v1.37`. | A whole run for each minor | v1.36 only ([#9](https://github.com/kyleroot/karpenter-provider-vultr/issues/9)) |
| O20 | Does `userData` run on a node's first boot? No test at any layer shows it; the lower layers only check that it is sent, base64-encoded. | A scenario still to be written (P01): a NodeClass whose cloud-init writes a file, and a pod that reads it through a `hostPath` mount. | One node | Never checked ([#16](https://github.com/kyleroot/karpenter-provider-vultr/issues/16)) |
| O21 | Is a managed pool with no NodeClaim collected on a real cluster? | A scenario still to be written (P02): create a pool through the API with the provider's labels and no NodeClaim; it is gone within a few minutes of becoming active. | One node for a few minutes | Never checked live; covered by properties |
| O22 | When a node's instance is destroyed in Vultr behind VKE's back, does VKE give the pool a new node, and does Karpenter retire the NodeClaim? The fake API and an integration spec assume both. | `DELETE /v2/instances/{id}` for a Karpenter node whose pool is `active`; watch `hack/e2e/pools.py --list`, the NodeClaim and the Node for thirty minutes. Tried once on 2026-12-22, on a pool that was stuck pending: the pool stayed, with no node. Not yet tried on an active pool. | One node for half an hour | Not yet observed |
| O23 | Does VKE ever remove a taint that is not on the pool, or put back a pool taint that was removed by hand? The fake assumes it only adds the pool's taints, once. | On a Karpenter node: `kubectl taint node <n> e2e-extra=1:NoSchedule`, and `kubectl taint node <n> e2e.karpenter.ksroot.com/test-`; look again after five minutes. Put the NodePool taint back afterwards. | None beyond a running scenario | Not yet observed |
| O24 | If the controller stops between creating a pool and recording it, is exactly one node launched? | Controller on a workstation: apply a workload, stop the controller as soon as the pool appears in `pools.py --list`, start it again. One pool, one node, one NodeClaim. | One node | Covered by properties and an integration spec; never checked live |
| O25 | Does a `LoadBalancer` Service keep working as Karpenter's nodes come and go? | A Service of type `LoadBalancer` over a Deployment on a test NodePool; replace its node (drift) and watch the Vultr load balancer's instances. Delete the Service afterwards: a load balancer bills on its own. | One node and one load balancer for some minutes | Never checked ([#36](https://github.com/kyleroot/karpenter-provider-vultr/issues/36)) |
| O26 | Do the published instructions work as written: [Installation](../../docs/installation.md) step by step, `examples/default.yaml`, and the `e2e` workflow in GitHub Actions? | With O05. The workflow needs the `VULTR_API_KEY` repository secret and has never been started. | With O05 | Never run |

### Not in the next run without a decision

Each of these costs noticeably more or carries more risk, and waits for the owner to ask for it.

| Id | Question | Why it waits |
|---|---|---|
| O13 | The largest number of node pools a cluster accepts, and the error when it is passed. Sixty were accepted on 2026-11-30. | Needs well over sixty nodes at once ([#15](https://github.com/kyleroot/karpenter-provider-vultr/issues/15)) |
| O14 | The account's instance limit and its error body. | Would have to exhaust the account's limit ([#15](https://github.com/kyleroot/karpenter-provider-vultr/issues/15)) |
| O15 | What VKE sets for `vke.vultr.com/gpu` on a GPU plan, and whether GPU plans work as VKE workers at all. | GPU plans are far dearer by the hour, and are off by default ([#19](https://github.com/kyleroot/karpenter-provider-vultr/issues/19), [#16](https://github.com/kyleroot/karpenter-provider-vultr/issues/16)) |
| O16 | A VKE cluster upgrade with Karpenter's nodes in place. | Its own run, with its own plan ([#10](https://github.com/kyleroot/karpenter-provider-vultr/issues/10)) |

### What a run cannot produce at will

These depend on Vultr's state and cannot be brought about by a test. A run notes them if they happen.

- A plan out of stock in the region at launch (the provider then avoids it for three minutes). Covered by unit and integration tests against recorded responses.
- A pool that never becomes active, and its `NodePoolStuckPending` event ([#18](https://github.com/kyleroot/karpenter-provider-vultr/issues/18)). Covered by a state-machine property.
- Rate limiting (429) and server errors from the Vultr API. Covered by unit tests; O04 shows whether any occurred.

## Scenarios still to be written

Each closes a gap in the coverage table below. Until written, the matching observation is made by hand.

| Id | Scenario | For |
|---|---|---|
| P01 | `nodeclass-user-data`: cloud-init from `userData` has run on the node | O20 |
| P02 | `lifecycle-orphan-pool`: a managed pool without a NodeClaim is collected | O21 |
| P03 | `storage-volume-survives-replacement`: a volume's data is there after its pod moves to a new node | O07 |
| P04 | `scheduling-tight-fit`: a pod that leaves only the DaemonSets' share free on its plan runs | O18 |
| P05 | `lifecycle-expiry`: a node past `expireAfter` is replaced | Expiry is covered by an integration spec only |

## Teardown

Teardown was changed after the run of 2026-12-22 and has since been tried only against a fake API, so the first real use is itself a test.

| Id | Check | Last result |
|---|---|---|
| T01 | `hack/e2e/down.sh` removes Karpenter's nodes, destroys the cluster and leaves the account empty. | Not passed (2026-12-22): a pool that never became active blocked the cluster's deletion |
| T02 | If a NodeClaim does not go, `down.sh` names it and the node pools in the way; if the destroy fails, the kubeconfig is still there. | Not yet run |
| T03 | `hack/cleanup-account.py` lists nothing afterwards. If a cluster cannot be deleted, its active pools are gone and the output names what is left. | Not yet run |

A pool that stays pending is reported after half an hour by a `NodePoolStuckPending` event on its NodeClaim ([#18](https://github.com/kyleroot/karpenter-provider-vultr/issues/18)). If that happens during a run, note the pool, its plan and the times: the half hour is a guess from two pools.

## Coverage

What the provider does, and where each thing is tested. "Lower layers" are the unit, property, fuzz and integration tests, which run on every push. A gap is said plainly.

| What | Lower layers | Live |
|---|---|---|
| Launch the cheapest plan that fits; bigger pods, bigger plans; packing | Properties in `pkg/cloudprovider`; integration "Provisioning" | S01, S04 |
| NodePool requirements and node selectors on the provider's labels | Integration "Provisioning" | S02 |
| Taints from the NodePool; startup taints | Unit; integration "Registration on VKE" | S03 |
| Registration, and VKE putting pool taints back | `pkg/controllers/node`; integration "Registration on VKE" | S01, S17, O03, O23 |
| Labels VKE sets, and DaemonSet sizing | Properties in `pkg/providers/instancetype`; integration "Limits, daemons and storage" | S15, S16, O02, O18; **gap:** tight fit (P04), GPU plans (O15) |
| Allocatable estimates and the `kubelet` field | Properties in `pkg/providers/instancetype`, with values measured on 2026-11-30 | O17 |
| Ephemeral storage | Integration | S05 |
| The capacity-type warning | `pkg/controllers/nodepool` | S06 |
| Block storage volumes | None: this is the CSI driver's | S07, O07; **gap:** P03 |
| Load balancers | None: this is the cloud controller manager's | O25 only |
| Consolidation: empty node, cheaper replacement | Integration "Consolidation" | S08, S09, O10 |
| Drift: NodeClass change, pool altered by hand | Properties; integration "Drift" | S10, S12 |
| Drift: NodePool template change (core's own check) | **Gap:** no integration spec | S11 |
| Expiry | Integration | **Gap:** P05 |
| NodePool limits | Integration | Not separately: every scenario's NodePool has a limit |
| Do-not-disrupt pods and disruption budgets (core's) | **Gap:** no integration spec ([#16](https://github.com/kyleroot/karpenter-provider-vultr/issues/16)) | None planned |
| `VultrNodeClass`: validation, readiness, finalizer | `pkg/controllers/nodeclass`, with a fuzz target; integration "Published manifests" | S14 |
| `VultrNodeClass` fields: `tag`, `vpcOnly`, `userData` | Unit: what is sent to the API | `tag` S10; `vpcOnly` S16; **gap:** `userData` (O20, P01) |
| Deleting a node; a pool still pending | State machine in `pkg/providers/instance/vke`; integration | S13, and every scenario's cleanup |
| A pool that never becomes active | State machine in `pkg/controllers/garbagecollection` | Cannot be produced at will |
| Garbage collection of orphaned pools | State machine | **Gap:** O21, P02 |
| Never touching pools the provider does not own | Properties in `vke` and `garbagecollection` | O09, O19 |
| A lost create response; a controller restart mid-launch | State machine; integration "NodeClaim lifecycle" | O24 |
| An instance replaced or destroyed behind Karpenter's back | Integration "NodeClaim lifecycle", on an assumption about VKE | O08, O22 |
| Out-of-stock plans | Unit, with recorded responses; integration | Cannot be produced at will |
| The Vultr API client: paging, retries, rate limits, decoding | Unit and fuzz in `pkg/vultr` | O04 |
| The plan catalogue: eligibility, prices, refresh | Properties in `pkg/providers/instancetype` and `pkg/controllers/catalogue` | O04 (plans offered and available) |
| The node pool quota setting | Unit | O13 |
| Metrics | Unit and properties in `pkg/metrics` and where they are recorded | O04, O06 |
| The chart: RBAC, two replicas, leader election, ServiceMonitor | `make chart-lint` renders it; **gap:** nothing runs it | O05, O06, O26 |
| The published examples and instructions | Integration "Published manifests" | O26 |
| Each Kubernetes minor | CI runs the integration suite on each | O12 |
| A cluster upgrade | None | O16 |
| Bring-up and teardown scripts | `hack/tests`, against a fake API | T01 to T03 |

## Without a cluster

Open checks that need no cluster and cost nothing, kept here so that they are not mistaken for live work:

- Run the example alert rules in [Monitoring](../../docs/monitoring.md#example-alerts) through `promtool check rules` ([#35](https://github.com/kyleroot/karpenter-provider-vultr/issues/35)).
- Integration specs for do-not-disrupt pods and disruption budgets, and for a NodePool template change causing drift ([#16](https://github.com/kyleroot/karpenter-provider-vultr/issues/16)). Both are core's behaviour, so a spec here guards the wiring, not the logic.
- A check of the controller's restart recovery at the level of the whole controller; today it is shown for the provider's parts ([#16](https://github.com/kyleroot/karpenter-provider-vultr/issues/16)).
- The integration suite on every Kubernetes minor VKE offers runs in CI on each push.

## Keeping this file

- A new scenario gets the next `S` number and a row here in the same change that adds it; a new question for a real cluster gets an `O` row, not only a line on an issue. `make docs-check` fails if a scenario folder is missing from this file or from the README's table.
- A new feature gets a row in the coverage table, or joins an existing one, in the change that adds it. A row with nothing below the live layer, or nothing in it, says "gap".
- Any statement in the docs or the code that something is "not yet tested" or "not yet observed" has a row here that would settle it.
- After a run, each row touched gets its result and the date. A result is never upgraded from memory: "passed" means Chainsaw said so.
- An observation that has been answered, and whose answer is in the code or the docs, is removed from here and recorded in the design notes.
