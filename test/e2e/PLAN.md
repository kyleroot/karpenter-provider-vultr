# Live test plan

Everything that is to be checked on a real VKE cluster, in one place: the scenarios in this folder, and the observations that are made by hand. A run works through this file from top to bottom, and its results are written back into it.

A live run spends money and needs the owner's agreement each time. The rules are in [the testing policy](../../policies/testing.md#runs-against-a-real-cluster); how to run the suite is in [the README](README.md).

**Last run: 2026-12-22**, VKE v1.36.8 in `ewr`, controller run from a workstation. Results are in the tables below and in [the design notes](../../docs/design.md).

Result words used here: **passed** (Chainsaw reported it passed), **ran through** (its steps were seen to succeed, but the run was stopped before Chainsaw reported), **not passed**, **not yet run**.

## Before the run

All of this is free, and any of it can stop the run.

1. The owner has agreed to this run, on this day.
2. No cluster is left from an earlier run. Check `hack/cleanup-account.py`, and that the state directory (`E2E_STATE_DIR`) holds no Terraform state of one: `up.sh` would take that cluster up again instead of making a new one. The cluster of 2026-12-22 is waiting for Vultr support ([#18](https://github.com/kyleroot/karpenter-provider-vultr/issues/18)). To go ahead while it is still there, which is the owner's decision, set both `E2E_STATE_DIR` and `E2E_LABEL` to new values, and do not let the new label be the beginning of the old one, because `down.sh` deletes every cluster whose name starts with its label.
3. The account holds nothing else: `hack/cleanup-account.py --everything` lists nothing. Without `--everything` it looks at clusters only, and would miss a volume or a load balancer. It needs `VULTR_TEST_ACCOUNT_EMAIL`, and deletes nothing unless `--delete` is given.
4. `make verify`, `make test` and `make e2e-lint` pass on the commit under test, and the commit is pushed. Note the commit.
5. There is an image of that commit: the `image` workflow publishes one for every push to `main`, tagged `sha-` and the first seven characters of the commit, which is what `up.sh` looks for before it creates anything. A push of several commits gives an image of the last one only; for any other commit, start the workflow by hand on a branch that ends at it. The workflow does not wait for `ci`, so check that `ci` is green on the commit too. Do not use the image of 2026-11-30: it is from before the faults found on 2026-12-22 were fixed. While the image is private, `up.sh` needs `GHCR_USERNAME` and `GHCR_TOKEN`.

## Order

The chart comes first, because it has never been installed on a cluster and everything else can go on without it. What can damage a node pool comes last, because a pool that is not active blocks teardown. Whatever goes wrong, go to step 8.

| Step | What | Answers | Why here |
|---|---|---|---|
| 1 | `hack/e2e/up.sh`, then the two exports it prints | T04; begins O05 and O26 | Blocks everything. If only the chart fails, go on as in [Without the chart](#without-the-chart) |
| 2 | Save the metrics (`metrics.py save`), and start the recorder: `hack/e2e/record.py watch <state dir>/run.jsonl &` | | Scenarios delete their nodes, so what the nodes were like can only be read during the run |
| 3 | `make e2e E2E_SELECTOR=smoke=true` (S01) | S01, and the chart's RBAC for launching and removing a node | One node, about ten minutes. If it fails, find out why before spending on the rest |
| 4 | `make e2e 2>&1 \| tee <state dir>/suite.log` (S01 to S22) | S01 to S22, O01 to O04, O07, O10, O11, O17, O18, O20, O21 | The whole suite, three scenarios at a time. The log holds the answers that scenarios print |
| 5 | Save the results: the metrics again and their `report`, `record.py report`, and the controller's log (`kubectl -n karpenter logs deploy/karpenter`). Then O19 | O04, O19 | Nothing after this can lose them |
| 6 | O26 with `examples/default.yaml`, and delete what it made. Then O24, O23 and O25, in that order, with `nodepool.yaml` and `workload.yaml` of `baseline-scale-up-down`; O06 if agreed | | Each needs a node for some minutes, and one node serves the last three. O23 needs a NodePool with a taint, which the example has not |
| 7 | O09 and O22 together, then O08 | | Half an hour each. O22 and O08 break a node on purpose, and what that does to its pool is not known |
| 8 | Stop the recorder, save the controller's log once more, then `hack/e2e/down.sh`, then step 3 of the list above again | T01 to T03 | Always, and also after a failure |
| 9 | Write the results into this file, the README's status line and the design notes | | |

If time or money runs short, leave out step 7 first, then step 6. O12 to O16 and O27 are not part of this run.

**How long:** about an hour to an hour and a half for step 4, half an hour for step 6, an hour for step 7, and half an hour for steps 1, 3 and 8 together. These are estimates from the three and a half to four minutes a node took to register on 2026-12-22; no full run has been timed.

### Without the chart

If the chart does not install, or its controller does not work, the rest of the plan can still be answered on the same cluster with the controller on a workstation, as on 2026-12-22. Keep `kubectl -n karpenter describe pods` and the controller's log first: they are the answer to O05. Then, so that two controllers never run at once:

```sh
export KUBECONFIG=<state dir>/kubeconfig
export VKE_CLUSTER_ID=$(terraform -chdir=hack/test-cluster output -state=<state dir>/terraform.tfstate -raw cluster_id)
helm uninstall karpenter --namespace karpenter
```

Run the controller as in [Development](../../docs/development.md#running-against-a-real-cluster), with its output also written to a file. `up.sh` would have made the shared VultrNodeClass at its end, so make it by hand: `kubectl apply -f test/e2e/common/nodeclass.yaml`. Then go on from step 2.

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
| S16 | `scheduling-vpc-only` | not yet run | New 2026-12-23. Whether a `vpcOnly` node joins at all has not been tried, nor whether it can pull an image. The labels are recorded as soon as the node is Ready, before a pod has to run: see O02. |
| S17 | `lifecycle-node-reboot` | not yet run | New 2026-12-23. Its output says whether VKE put the taints back after a reboot: see O03. |
| S18 | `nodeclass-user-data` | not yet run | New 2026-12-23. A pod mounts a file that the NodeClass's cloud-init writes, and cannot start without it. Answers O20. |
| S19 | `lifecycle-orphan-pool` | not yet run | New 2026-12-23. Makes a pool through the Vultr API with the provider's labels and no NodeClaim, on plan `vc2-1c-2gb`. Answers O21. |
| S20 | `storage-volume-survives-replacement` | not yet run | New 2026-12-23. Deletes the NodeClaim under a pod with a volume and reads the volume on the new node. Whether VKE's volumes move between nodes at all has not been observed: see O07. |
| S21 | `scheduling-tight-fit` | not yet run | New 2026-12-23. A 1600m pod on a NodePool of `vc2` plans; fails if a second node is launched for it. Answers O18. |
| S22 | `lifecycle-expiry` | not yet run | New 2026-12-23. `expireAfter: 10m`; takes about a quarter of an hour. |

The nine that passed ran against a build from before several later changes (the wording fix for "pool not active", the taint repair, stuck-pool reporting, the metrics, the extra labels). One clean run of all twenty-two on one commit is wanted before a release.

## Observations

Checks that are read off by a person, because the answer is not known in advance or is a measurement. Commands are given as they are expected to work; those not yet tried say so.

### During the suite

The suite's nodes are gone when it ends, so these are read from what was saved while it ran: its log, the metrics, and the recorder's file (`hack/e2e/record.py`, written 2026-12-24 and not yet used on a real run).

| Id | Question | How | Last answer |
|---|---|---|---|
| O01 | While `drift-nodepool-template` replaced its node on 2026-12-22, the NodePool briefly had two new NodeClaims (a `vc2-2c-2gb`, and 45 seconds later a `vc2-1c-2gb`). Why? | `hack/e2e/record.py report`: the NodeClaims of `e2e-drift-pool`, with their plans and times. Then the controller's log for that NodePool. Look for a replacement that was abandoned for a cheaper one. | Seen once, not explained ([#20](https://github.com/kyleroot/karpenter-provider-vultr/issues/20)) |
| O02 | What does VKE set for `vke.vultr.com/private-only-node` on a `vpcOnly` node, and which Calico DaemonSet runs there? | The output of S16's step "record the labels and DaemonSet pods of a VPC-only node". If the label has a steady value, declare it in `pkg/cloudprovider` and say so in [Resources](../../docs/resources.md). | Not yet observed |
| O03 | Does VKE put a pool's taints back after a reboot, as it does 13 to 40 seconds after a node first joins? | The output of S17: "unregistered taint seen in the three minutes after the reboot". Compare with `karpenter_vultr_node_unregistered_taints_removed_total` in the metrics report. | Not yet observed |
| O04 | What did the run cost in API calls, and how long did pools take? | The report from `hack/e2e/metrics.py`: requests by operation and status, retries, 429s, the wait for a pool's node, taints removed. Put the figures in the design notes; they replace the hand timings there. Any 5xx or `error` status is a finding. | Not yet collected ([#35](https://github.com/kyleroot/karpenter-provider-vultr/issues/35)) |
| O17 | How far is Karpenter's estimate of a node's allocatable resources from what the node reports? The kubelet's reservations were measured on plans up to 4 GB only (2026-11-30). | `hack/e2e/record.py report` compares the two for every node it saw. An estimate above the real figure is a fault. S09 launches a larger plan. | Measured on small plans only |
| O18 | Does a pod that only just fits its plan run? On 2026-12-22 one did not, because kube-proxy's share had been left out of the sizing. | S21 is the deliberate case. For the others, `hack/e2e/record.py report`: no NodePool has more NodeClaims than its scenario needs. | Fault fixed 2026-12-22; not yet confirmed on a cluster |
| O19 | Is anything left that the suite did not make, and is the system pool as it was? | Before teardown: `hack/e2e/pools.py --list` shows no managed pool once the scenarios have cleaned up, and the system pool still has its one node and `auto_scaler=false`. | Clean on 2026-11-30; one stuck pool on 2026-12-22 |

### Needing their own setup

| Id | Question | How | Cost | Last answer |
|---|---|---|---|---|
| O05 | Does the suite pass with the chart installed in the cluster, including the chart's RBAC for the node controller? | Run the whole plan through `hack/e2e/up.sh` instead of a workstation controller. | The same suite again; needs an image ([#13](https://github.com/kyleroot/karpenter-provider-vultr/issues/13)) | Never run |
| O06 | Does a Prometheus scrape the controller through the chart's ServiceMonitor, and through the plain scrape job in [Monitoring](../../docs/monitoring.md)? | With O05: install a Prometheus Operator, set `serviceMonitor.enabled=true`, and query `karpenter_vultr_api_requests_total`. Not yet tried; expect to adjust the page. | One more small workload on the system node | Never run ([#35](https://github.com/kyleroot/karpenter-provider-vultr/issues/35)) |
| O07 | Does a block storage volume survive its pod moving to a replacement node? Do the PersistentVolumes carry node affinity? | S20 does this and prints the PersistentVolume's node affinity. If it fails, look at its output before the scenario: the behaviour is not known. | With S20 | Not yet observed ([#15](https://github.com/kyleroot/karpenter-provider-vultr/issues/15), [#16](https://github.com/kyleroot/karpenter-provider-vultr/issues/16)) |
| O08 | Does VKE replace a node that stays NotReady inside a pool, and what does Karpenter then see? | Halt a Karpenter node's instance (`POST /v2/instances/{id}/halt`) and watch the pool's `nodes` and the NodeClaim for thirty minutes. Not yet tried. | One node for half an hour | Not yet observed ([#15](https://github.com/kyleroot/karpenter-provider-vultr/issues/15)) |
| O09 | Does VKE's own cluster autoscaler leave pools with `auto_scaler=false` alone in every case? | With pending pods that no NodePool accepts, watch for thirty minutes that no pool's `node_quantity` changes: `hack/e2e/pools.py --list`, and the Vultr console for the system pool. | None beyond the cluster | Not yet observed ([#15](https://github.com/kyleroot/karpenter-provider-vultr/issues/15)) |
| O10 | VKE's system pods without node selectors (`calico-typha`, `snapshot-controller`, `irsa-webhook`) land on Karpenter's nodes and turn "remove an empty node" into "replace it". How often, and is a mitigation worth documenting? | `hack/e2e/record.py report` lists the pods VKE runs on Karpenter's nodes, other than those of DaemonSets. Compare with S08's nodes. | None | Seen on 2026-11-30, not measured ([#15](https://github.com/kyleroot/karpenter-provider-vultr/issues/15)) |
| O11 | How long do nodes of different plan families take to become Ready? On 2026-11-30: 2m37s (`vhf-1c-2gb`), 3m53s (`vc2-1c-2gb`), 7m16s (`vhp-2c-4gb-amd`), three samples on a cluster minutes old. | `hack/e2e/record.py report` gives each NodeClaim's plan and its time to register and to be Ready; O04 has the wait for the pool's node. S15 adds a `vhf` sample and S02 a `vhp` one. | None | Three samples ([#15](https://github.com/kyleroot/karpenter-provider-vultr/issues/15)) |
| O12 | Does the suite pass on each Kubernetes minor VKE offers? | Repeat step 2 with `E2E_KUBERNETES=v1.35` and `v1.37`. | A whole run for each minor | v1.36 only ([#9](https://github.com/kyleroot/karpenter-provider-vultr/issues/9)) |
| O20 | Does `userData` run on a node's first boot? No test at any layer shows it; the lower layers only check that it is sent, base64-encoded. | S18. If its pod never starts, look on the node for `/etc/karpenter-e2e-marker` and at `/var/log/cloud-init.log` before the scenario: how VKE treats a pool's user data on its own node image has not been observed. | With S18 | Never checked ([#16](https://github.com/kyleroot/karpenter-provider-vultr/issues/16)) |
| O21 | Is a managed pool with no NodeClaim collected on a real cluster? | S19. | With S19 | Never checked live; covered by properties |
| O22 | When a node's instance is destroyed in Vultr behind VKE's back, does VKE give the pool a new node, and does Karpenter retire the NodeClaim? The fake API and an integration spec assume both. | `DELETE /v2/instances/{id}` for a Karpenter node whose pool is `active`; watch `hack/e2e/pools.py --list`, the NodeClaim and the Node for thirty minutes. Tried once on 2026-12-22, on a pool that was stuck pending: the pool stayed, with no node. Not yet tried on an active pool. | One node for half an hour | Not yet observed |
| O23 | Does VKE ever remove a taint that is not on the pool, or put back a pool taint that was removed by hand? The fake assumes it only adds the pool's taints, once. | On a Karpenter node: `kubectl taint node <n> e2e-extra=1:NoSchedule`, and `kubectl taint node <n> e2e.karpenter.ksroot.com/test-`; look again after five minutes. Put the NodePool taint back afterwards. | None beyond a running scenario | Not yet observed |
| O24 | If the controller stops between creating a pool and recording it, is exactly one node launched? | Apply a workload and stop the controller as soon as the pool appears in `pools.py --list` (`kubectl -n karpenter scale deploy/karpenter --replicas=0`, or stop it on the workstation); start it again. One pool, one node, one NodeClaim. | One node | Covered by properties and an integration spec; never checked live |
| O25 | Does a `LoadBalancer` Service keep working as Karpenter's nodes come and go? | A Service of type `LoadBalancer` over a Deployment on a test NodePool; replace its node (drift) and watch the Vultr load balancer's instances. Delete the Service afterwards: a load balancer bills on its own. | One node and one load balancer for some minutes | Never checked ([#36](https://github.com/kyleroot/karpenter-provider-vultr/issues/36)) |
| O26 | Do the published instructions work as written: [Installation](../../docs/installation.md) step by step, `examples/default.yaml` (with its CPU limit lowered to 8 for the test), and the `e2e` workflow in GitHub Actions? | With O05. The workflow needs the `VULTR_API_KEY` repository secret and has never been started. | With O05 | Never run |

### Not in the next run without a decision

Each of these costs noticeably more or carries more risk, and waits for the owner to ask for it.

| Id | Question | Why it waits |
|---|---|---|
| O13 | The largest number of node pools a cluster accepts, and the error when it is passed. Sixty were accepted on 2026-11-30. | Needs well over sixty nodes at once ([#15](https://github.com/kyleroot/karpenter-provider-vultr/issues/15)) |
| O14 | The account's instance limit and its error body. | Would have to exhaust the account's limit ([#15](https://github.com/kyleroot/karpenter-provider-vultr/issues/15)) |
| O15 | What VKE sets for `vke.vultr.com/gpu` on a GPU plan, and whether GPU plans work as VKE workers at all. | GPU plans are far dearer by the hour, and are off by default ([#19](https://github.com/kyleroot/karpenter-provider-vultr/issues/19), [#16](https://github.com/kyleroot/karpenter-provider-vultr/issues/16)) |
| O16 | A VKE cluster upgrade with Karpenter's nodes in place. | Its own run, with its own plan ([#10](https://github.com/kyleroot/karpenter-provider-vultr/issues/10)) |
| O27 | Do the [guides](../../docs/guides/_index.md) work as written? Apply each one's manifests in turn and do what the page says; take the "not yet tested live" line off a guide that held. | A few nodes for an hour or so, on top of the suite ([#36](https://github.com/kyleroot/karpenter-provider-vultr/issues/36)) |

### What a run cannot produce at will

These depend on Vultr's state and cannot be brought about by a test. A run notes them if they happen.

- A plan out of stock in the region at launch (the provider then avoids it for three minutes). Covered by unit and integration tests against recorded responses.
- A pool that never becomes active, and its `NodePoolStuckPending` event ([#18](https://github.com/kyleroot/karpenter-provider-vultr/issues/18)). Covered by a state-machine property.
- An `active` pool that VKE keeps refusing to delete, and its `NodePoolDeletionRefused` event ([#18](https://github.com/kyleroot/karpenter-provider-vultr/issues/18)). The refusal was seen on 2026-12-22; whether it can last is not known. Covered by a state-machine property and an integration spec.
- Rate limiting (429) and server errors from the Vultr API. Covered by unit tests; O04 shows whether any occurred.

## Bring-up and teardown

Both were changed after the run of 2026-12-22, and `down.sh` again on 2026-12-24 to remove volumes and load balancers before the cluster. They have since been tried only against fakes and stand-ins (`make test-scripts`), so the first real use is itself a test.

| Id | Check | Last result |
|---|---|---|
| T01 | `hack/e2e/down.sh` removes Karpenter's nodes, destroys the cluster and leaves the account empty. | Not passed (2026-12-22): a pool that never became active blocked the cluster's deletion |
| T02 | If a NodeClaim does not go, `down.sh` names it and the node pools in the way; if the destroy fails, the kubeconfig is still there. | Not yet run |
| T03 | `hack/cleanup-account.py --everything` lists nothing afterwards: no cluster, instance, volume, load balancer or VPC. If a cluster cannot be deleted, its active pools are gone, the output names what is left, and `down.sh` exits with an error. | Not yet run |
| T04 | `hack/e2e/up.sh` waits for the system node pool to be `active` before it uses the cluster. Note how long `terraform apply` took, and how long the pool took after it: the limits (30 and 15 minutes) are not based on a measured bring-up. | Not yet run |

A pool that stays pending is reported after half an hour by a `NodePoolStuckPending` event on its NodeClaim ([#18](https://github.com/kyleroot/karpenter-provider-vultr/issues/18)). If that happens during a run, note the pool, its plan and the times: the half hour is a guess from two pools.

## Coverage

What the provider does, and where each thing is tested. "Lower layers" are the unit, property, fuzz and integration tests, which run on every push. A gap is said plainly.

| What | Lower layers | Live |
|---|---|---|
| Launch the cheapest plan that fits; bigger pods, bigger plans; packing | Properties in `pkg/cloudprovider`; integration "Provisioning" | S01, S04 |
| NodePool requirements and node selectors on the provider's labels | Integration "Provisioning" | S02 |
| Taints from the NodePool; startup taints | Unit; integration "Registration on VKE" | S03 |
| Registration, and VKE putting pool taints back | `pkg/controllers/node`; integration "Registration on VKE" | S01, S17, O03, O23 |
| Labels VKE sets, and DaemonSet sizing | Properties in `pkg/providers/instancetype`; integration "Limits, daemons and storage" | S15, S16, S21, O02, O18; **gap:** GPU plans (O15) |
| Allocatable estimates and the `kubelet` field | Properties in `pkg/providers/instancetype`, with values measured on 2026-11-30 | O17 |
| Ephemeral storage | Integration | S05 |
| The capacity-type warning | `pkg/controllers/nodepool` | S06 |
| Block storage volumes | None: this is the CSI driver's | S07, S20, O07 |
| Load balancers | None: this is the cloud controller manager's | O25 only |
| Consolidation: empty node, cheaper replacement | Integration "Consolidation" | S08, S09, O10 |
| Drift: NodeClass change, pool altered by hand | Properties; integration "Drift" | S10, S12 |
| Drift: NodePool template change (core's own check) | Integration "NodePool template drift" | S11 |
| Expiry | Integration | S22 |
| NodePool limits | Integration | Not separately: every scenario's NodePool has a limit |
| Do-not-disrupt pods and disruption budgets (core's) | Integration "Holding disruption back" | None planned |
| `VultrNodeClass`: validation, readiness, finalizer | `pkg/controllers/nodeclass`, with a fuzz target; integration "Published manifests" | S14 |
| `VultrNodeClass` fields: `tag`, `vpcOnly`, `userData` | Unit: what is sent to the API | `tag` S10; `vpcOnly` S16; `userData` S18 |
| Deleting a node; a pool still pending | State machine in `pkg/providers/instance/vke`; integration | S13, and every scenario's cleanup |
| A pool that never becomes active | State machine in `pkg/controllers/garbagecollection` | Cannot be produced at will |
| An active pool that VKE refuses to delete | State machine in `pkg/controllers/garbagecollection`; integration "NodeClaim lifecycle" | Cannot be produced at will |
| Garbage collection of orphaned pools | State machine | S19 |
| Never touching pools the provider does not own | Properties in `vke` and `garbagecollection` | O09, O19 |
| A lost create response; a controller restart mid-launch | State machine; integration "NodeClaim lifecycle" and "Controller restart" | O24 |
| An instance replaced or destroyed behind Karpenter's back | Integration "NodeClaim lifecycle", on an assumption about VKE | O08, O22 |
| Out-of-stock plans | Unit, with recorded responses; integration | Cannot be produced at will |
| The Vultr API client: paging, retries, rate limits, decoding | Unit and fuzz in `pkg/vultr` | O04 |
| The plan catalogue: eligibility, prices, refresh | Properties in `pkg/providers/instancetype` and `pkg/controllers/catalogue` | O04 (plans offered and available) |
| The node pool quota setting | Unit | O13 |
| Metrics and the example alert rules | Unit and properties in `pkg/metrics` and where they are recorded; `make alerts-check` for the rules | O04, O06 |
| The chart: RBAC, two replicas, leader election, ServiceMonitor | `make chart-test` runs it on a local cluster against a fake Vultr API, without launching a node; the ServiceMonitor is only rendered | O05, O06, O26 |
| The published examples, instructions and guides | Integration "Published manifests" and "Guides" | O26, O27 |
| Each Kubernetes minor | CI runs the integration suite on each | O12 |
| A cluster upgrade | None | O16 |
| Bring-up and teardown scripts, and a node pool that never becomes active or refuses deletion | `hack/tests`, against a fake API and stand-ins for Terraform and `kubectl` | T01 to T04 |

## Without a cluster

Open checks that need no cluster and cost nothing, kept here so that they are not mistaken for live work:

- The example alert rules in [Monitoring](../../docs/monitoring.md#example-alerts) are checked and tested with `promtool` in CI on each push (`make alerts-check`).
- The integration suite on every Kubernetes minor VKE offers runs in CI on each push.

## Keeping this file

- A new scenario gets the next `S` number and a row here in the same change that adds it; a new question for a real cluster gets an `O` row, not only a line on an issue. `make docs-check` fails if a scenario folder is missing from this file or from the README's table.
- A new feature gets a row in the coverage table, or joins an existing one, in the change that adds it. A row with nothing below the live layer, or nothing in it, says "gap".
- Any statement in the docs or the code that something is "not yet tested" or "not yet observed" has a row here that would settle it.
- After a run, each row touched gets its result and the date. A result is never upgraded from memory: "passed" means Chainsaw said so.
- An observation that has been answered, and whose answer is in the code or the docs, is removed from here and recorded in the design notes.
