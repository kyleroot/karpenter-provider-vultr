# Live test plan

Everything that is to be checked on a real VKE cluster, in one place: the scenarios in this folder, and the observations that are made by hand. A run works through this file from top to bottom, and its results are written back into it.

A live run spends money and needs the owner's agreement each time. The rules are in [the testing policy](../../policies/testing.md#runs-against-a-real-cluster); how to run the suite is in [the README](README.md).

**Last run: 2027-01-01**, VKE v1.36.8 in `ewr`, with the scenarios and the image of commit `997b8bd`, on a cluster like that of the run before, with one replica and Karpenter 1.16. Only the suite ran, after S01 by itself. **All 22 scenarios passed: the first [clean run](../../policies/releases.md)**, in 50 minutes. Every node registered within 191 seconds.

**2026-12-31, the second run of that day:** VKE v1.36.8 in `ewr`, with the image of commit `ea50155`, on a cluster whose system node is private and calls out through a NAT Gateway, with the chart installed by `hack/e2e/up.sh`, one replica and Karpenter 1.16. In the suite, with nothing beside it, 20 of 22 scenarios passed. S03 and S09 got in each other's way, and were changed afterwards. S23, the GPU node, was tried for the first time and did not pass.

The first run of that day was in `ord`. The suite ran twice, and 21 of 22 passed each time:

- With the image of commit `9db95b3`, all but S16, for a fault in the provider that was fixed the same day (O02).
- With the image of commit `1af6b45`, which has that fix, all but S12: its node took 13 minutes to register, and the scenario stopped waiting (O37).

So each scenario of the suite passed at least once that day. Results are in the tables below and in [the design notes](../../docs/design.md#milestones). The runs before them were on 2026-12-30, in `ord`, when 17 of 22 passed, and on 2026-12-22, in `ewr`, with the controller run from a workstation.

**2026-12-26:** a check of what VKE does when a node pool is resized, with calls made by hand on a cluster of VKE v1.36.8 in `ewr`. Neither the provider nor the suite was run. The results are in [the design notes](../../docs/design.md#milestones), and shared node pools were built on them the same day.

Result words used here: **passed** (Chainsaw reported it passed), **ran through** (its steps were seen to succeed, but the run was stopped before Chainsaw reported), **not passed**, **not yet run**.

## Before the run

All of this is free, and any of it can stop the run.

1. The owner has agreed to this run, on this day.
2. No cluster is left from an earlier run. Check `hack/cleanup-account.py`, and that the state directory (`E2E_STATE_DIR`) holds no Terraform state of one: `up.sh` would take that cluster up again instead of making a new one. The cluster of 2026-12-22 is waiting for Vultr support ([#18](https://github.com/kyleroot/karpenter-provider-vultr/issues/18)). To go ahead while it is still there, which is the owner's decision, set both `E2E_STATE_DIR` and `E2E_LABEL` to new values, and do not let the new label be the beginning of the old one, because `down.sh` deletes every cluster whose name starts with its label. This worked on 2026-12-30. Keep the settings in a file and load it for **every** command: without them `down.sh` goes for the older cluster. `up.sh` ends with the whole command for `down.sh`.
3. The account holds nothing else: `hack/cleanup-account.py --everything` lists nothing, or only the cluster of 2026-12-22, its node pool and its network. Without `--everything` it looks at clusters only, and would miss a volume or a load balancer. It needs `VULTR_TEST_ACCOUNT_EMAIL`, and deletes nothing unless `--delete` is given.
4. `make verify`, `make test` and `make e2e-lint` pass on the commit under test, and the commit is pushed. Note the commit.
5. There is an image of that commit: the `image` workflow publishes one for every push to `main`, tagged `sha-` and the first seven characters of the commit, which is what `up.sh` looks for before it creates anything. A push of several commits gives an image of the last one only; for any other commit, start the workflow by hand on a branch that ends at it. The workflow does not wait for `ci`, so check that `ci` is green on the commit too. Do not use the image of 2026-11-30: it is from before the faults found on 2026-12-22 were fixed. The image is public (since 2026-12-27), so `up.sh` needs no login for it.
6. The API key's access control list will admit the cluster's nodes, because the controller calls the API from one of them. Since the change to private nodes that is one address, the NAT Gateway's, which `up.sh` prints before it installs the chart. With `E2E_PRIVATE_NODES=false` it is the system node's own. Add it then, with the owner's agreement, and take it out again at teardown.
7. The NAT Gateway is part of the cost the owner agrees to: $0.03 an hour, or about $21.90 for a month of 730 hours. That is the price the maintainer gave on 2026-12-31. The API said $20 a month for the gateway of that day, which is $0.03 an hour for a month of 672 hours. `up.sh` prints what the API says once the gateway is there.

## Order

The chart comes first, because everything else can go on without it. What can damage a node pool comes last, because a pool that is not active blocks teardown. Whatever goes wrong, go to step 8.

| Step | What | Answers | Why here |
|---|---|---|---|
| 1 | `hack/e2e/up.sh`, then the two exports it prints | T04; begins O05 and O26 | Blocks everything. If only the chart fails, go on as in [Without the chart](#without-the-chart) |
| 2 | Save the metrics (`metrics.py save`), and start the recorder: `hack/e2e/record.py watch <state dir>/run.jsonl &` | | Scenarios delete their nodes, so what the nodes were like can only be read during the run |
| 3 | `make e2e E2E_SELECTOR=smoke=true` (S01) | S01, and the chart's RBAC for launching and removing a node | One node, about ten minutes. If it fails, find out why before spending on the rest |
| 4 | `make e2e 2>&1 \| tee <state dir>/suite.log` (S01 to S22) | S01 to S22, O01, O02, O04, O10, O11, O17, O21, O30 | The whole suite, three scenarios at a time. The log holds the answers that scenarios print |
| 5 | Save the results: the metrics again and their `report`, `record.py report`, and the controller's log (`kubectl -n karpenter logs deploy/karpenter`). Then O19 | O04, O19 | Nothing after this can lose them |
| 6 | O26 with `examples/default.yaml`, and delete what it made. Then O24 and O23, in that order, with `nodepool.yaml` and `workload.yaml` of `baseline-scale-up-down`, and O25 with the workload under [O25 in detail](#o25-in-detail); O06 if agreed | | Each needs a node for some minutes. One node serves O24 and O23; O25 needs two of its own, and a third while each is replaced. O23 needs a NodePool with a taint, which the example has not |
| 6a | Only if agreed for this run: S23, with `hack/e2e/gpu.sh` | S23, O15 | One GPU node, half an hour to three quarters. See [run A](#a-one-gpu-node). Before step 7, which may leave a pool stuck |
| 7 | O31 and O22, then O08 | | Half an hour each. O22 and O08 break a node on purpose. On 2026-12-30 and 2026-12-31 their pools could be deleted afterwards. Give checks that run side by side plans of 2 vCPUs: see O10 |
| 8 | Stop the recorder, save the controller's log once more, then `hack/e2e/down.sh`, then step 3 of the list above again | T01 to T03, T05, O32 | Always, and also after a failure |
| 9 | Write the results into this file, the README's status line and the design notes | | |

If time or money runs short, leave out step 7 first, then step 6. O12 to O16, O27 to O29, O33 to O36, O39 and O40 are not part of a run unless [it says so](#the-next-run); most have [a run of their own](#further-runs).

**How long:** about an hour to an hour and a half for step 4, half an hour for step 6, an hour for step 7, and half an hour for steps 1, 3 and 8 together. On 2026-12-30 step 1 took about 8 minutes, step 3 five, step 4 one hour and step 8 one, and the whole run, with two reruns and the checks by hand, under three hours. It cost $1.68. On 2026-12-31 step 1 took ten minutes, the suite 39 minutes the first time and 51 the second, and step 8 under a minute. With both, the overlay scenarios and all the checks by hand, the run took three hours and a half and cost $3.49. The run in `ewr` the same day, with one suite of 46 minutes, a GPU node, node repair and the checks by hand, took the same time and cost $2.26. On 2027-01-01 the suite alone, of 50 minutes, took an hour and ten minutes from the first step to the end of the teardown, and cost $1.19: each node is billed for a full hour, however soon it goes. Reruns of a scenario run alone: beside other checks, their nodes and VKE's own pods get in each other's way.

### The next run

Not yet agreed. The clean run that the first alpha release needs was on 2027-01-01. Beta needs three, in at least two regions, on every Kubernetes minor version that VKE offers, and one of them with two replicas: see [Release stages](../../policies/releases.md#beta).

It could also answer how long a GPU node takes to join, with a node pool made directly through the Vultr API: see [run A](#a-one-gpu-node).

Beyond that, a run of its own is needed for each of these: the other Kubernetes versions and the upgrades (C and E), the survey (B), the limits (D), O27, O33 to O35, and O39, for which `up.sh` first needs a setting for two replicas. Still open besides: what is left of O23, O26 and O40.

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
| S01 | `baseline-scale-up-down` | passed (2027-01-01) | Twice that day: alone as the smoke test (250 s), and in the suite. |
| S02 | `scheduling-node-selector` | passed (2027-01-01) | |
| S03 | `scheduling-taints-tolerations` | passed (2027-01-01) | On 2026-12-31 it passed in both suites in `ord`. In `ewr` a second node appeared in its NodePool: Karpenter was replacing a node of S09 that held only a `calico-typha` pod, and of the NodePools that fitted, this one came first. Such pods have a NodePool of their own since (`common/nodepool.yaml`, O10). |
| S04 | `scheduling-instance-size` | passed (2027-01-01) | |
| S05 | `scheduling-ephemeral-storage` | passed (2027-01-01) | |
| S06 | `scheduling-capacity-type-warning` | passed (2027-01-01) | |
| S07 | `storage-block-volume` | passed (2027-01-01) | |
| S08 | `consolidation-empty-node` | passed (2027-01-01) | Its two nodes were in one pool, and only the empty one went. |
| S09 | `consolidation-replace-node` | passed (2027-01-01) | Its two small nodes became one after seven minutes, and it took 17 minutes in all. The step waited ten for that, 20 since. Not passed in `ewr` on 2026-12-31, when its large node was still there after 14 minutes: a small extra node with only a `calico-typha` pod had to go first, see S03. Passed in `ord` that day. On 2026-12-30 a `calico-typha` pod had led to a second small node (O10). |
| S10 | `drift-nodeclass` | passed (2027-01-01) | |
| S11 | `drift-nodepool-template` | passed (2027-01-01) | |
| S12 | `drift-pool-altered` | passed (2027-01-01) | On 2026-12-31 it passed in the first suite, the first time since the fix of [#82](https://github.com/kyleroot/karpenter-provider-vultr/issues/82): the new pool got a name of its own. Not passed in the second, on commit `1af6b45`: its first node registered after 783 seconds and was Ready after 830, and the scenario waited 14 minutes for the pod (20 since). The pool had not been altered yet (O37). |
| S13 | `lifecycle-rapid-delete-pending` | passed (2027-01-01) | |
| S14 | `lifecycle-nodeclass-finalizer` | passed (2027-01-01) | |
| S15 | `scheduling-vke-labels` | passed (2027-01-01) | With the expectation corrected on 2026-12-30 ([#84](https://github.com/kyleroot/karpenter-provider-vultr/issues/84)). |
| S16 | `scheduling-vpc-only` | passed (2027-01-01) | On 2026-12-31 it passed in the second suite, and by itself beside an ordinary NodePool, both with the fix described under O02, and not in the first suite, whose image did not have it; the scenario also expected no `ExternalIP`, but VKE lists the private address there too, and an IPv6 address. It now looks for a public IPv4 address only. |
| S17 | `lifecycle-node-reboot` | passed (2027-01-01) | On 2026-12-30 the node was Ready again after 41 seconds, and the unregistered taint was not seen in the three minutes after. |
| S18 | `nodeclass-user-data` | passed (2027-01-01) | |
| S19 | `lifecycle-orphan-pool` | passed (2027-01-01) | |
| S20 | `storage-volume-survives-replacement` | passed (2027-01-01) | The volume's data was there on the new node. The PersistentVolume carries no node affinity (seen on 2026-12-30). |
| S21 | `scheduling-tight-fit` | passed (2027-01-01) | On 2026-12-30 one node was launched, a `vc2-4c-8gb`. |
| S22 | `lifecycle-expiry` | passed (2027-01-01) | |
| S23 | `gpu-scale-up-down` | not passed (2026-12-31) | The GPU node did not register within Karpenter's 15 minutes, see O15. **Not part of `make e2e`**: only `hack/e2e/gpu.sh` runs it, see [run A](#a-one-gpu-node). Its manifests go through Karpenter's scheduler in the integration suite. |
| S24 | `overlay-price` | passed (2026-12-31) | **Not part of `make e2e`**, as is S25: only `hack/e2e/overlay.sh` runs them, see O29. |
| S25 | `overlay-resource` | passed (2026-12-31) | |

The run of 2027-01-01 was a clean one: S01 to S22 on one commit. The first alpha release needs one, and beta three: see [Release stages](../../policies/releases.md).

## Observations

Checks that are read off by a person, because the answer is not known in advance or is a measurement. Commands are given as they are expected to work; those not yet tried say so.

### During the suite

The suite's nodes are gone when it ends, so these are read from what was saved while it ran: its log, the metrics, and the recorder's file (`hack/e2e/record.py`).

| Id | Question | How | Last answer |
|---|---|---|---|
| O01 | While `drift-nodepool-template` replaced its node on 2026-12-22, the NodePool briefly had two new NodeClaims (a `vc2-2c-2gb`, and 45 seconds later a `vc2-1c-2gb`). Why? | `hack/e2e/record.py report`: the NodeClaims of `e2e-drift-pool`, with their plans and times. Then the controller's log for that NodePool. Look for a replacement that was abandoned for a cheaper one. | Not seen when S11 passed on 2026-12-30: one replacement. In the suite that day one drift decision for its node made three NodeClaims, two of them for pods of other NodePools that were waiting at that moment. That may be the explanation of 2026-12-22 as well; it was not proved ([#20](https://github.com/kyleroot/karpenter-provider-vultr/issues/20)) |
| O02 | What does VKE set for `vke.vultr.com/private-only-node` on a `vpcOnly` node, and which Calico DaemonSet runs there? | The output of S16's step "record the labels and DaemonSet pods of a VPC-only node". If the label has a steady value, declare it in `pkg/cloudprovider` and say so in [Resources](../../docs/resources.md). | 2026-12-31: `true`, and `calico-node-private` runs there in place of `calico-node`, also with 250m CPU. The provider had declared the label absent. Karpenter therefore left that DaemonSet out, if it had looked at an ordinary NodePool first, and launched six `vc2-1c-2gb` nodes one after another for a pod that did not fit. The label is declared since, and S16 passed with the change, beside an ordinary NodePool ([#19](https://github.com/kyleroot/karpenter-provider-vultr/issues/19)) |
| O04 | What did the run cost in API calls, and how long did launches wait for a node? | The report from `hack/e2e/metrics.py`: requests by operation and status, retries, 429s, the wait for a node, taints removed. Put the figures in the design notes; they replace the hand timings there. Any 5xx or `error` status is a finding. | 2026-12-31, with #80: 605 requests in the suite's 39 minutes, no 429, no server error, no refusal, no retry; each of 27 NodeClaims had its node within 10 seconds. The run before, 2026-12-30: 743 requests in an hour, 63 of them refused for a duplicate name ([#35](https://github.com/kyleroot/karpenter-provider-vultr/issues/35)). 2027-01-01: 683 requests, none refused, retried or rate-limited: 591 listed the pools, 16 pools were created, 12 times pools were resized, 13 nodes and 17 pools were deleted. 29 launches waited 1.9 seconds for their node on average, 10 at most |
| O17 | How far is Karpenter's estimate of a node's allocatable resources from what the node reports? The kubelet's reservations were measured on plans up to 4 GB only (2026-11-30). | `hack/e2e/record.py report` compares the two for every node it saw. An estimate above the real figure is a fault. S09 launches a larger plan. | 2026-12-30 and 2026-12-31: never above the real figure, on `vc2` plans of 1, 2 and 4 vCPUs (2 and 8 GB), `vhf-2c-2gb` and `vhp-2c-2gb-amd`. CPU is exact, memory about 1 to 2% low. The same day in `ewr` a `vc2-6c-16gb`: CPU exact, memory 2.7% low. Larger plans: O28 |
| O19 | Is anything left that the suite did not make, and is the system pool as it was? | Before teardown: `hack/e2e/pools.py --list` shows no managed pool once the scenarios have cleaned up, and the system pool still has its one node and `auto_scaler=false`. | 2026-12-30, 2026-12-31 and 2027-01-01: clean |

### Needing their own setup

| Id | Question | How | Cost | Last answer |
|---|---|---|---|---|
| O05 | Does the suite pass with the chart installed in the cluster, including the chart's RBAC for the node controller? | Run the whole plan through `hack/e2e/up.sh` instead of a workstation controller. | The same suite again; needs an image ([#13](https://github.com/kyleroot/karpenter-provider-vultr/issues/13)) | 2026-12-31: the chart, its RBAC and the node controller work, with one replica. The suite ran twice and 21 of 22 passed each time; no failure came from the chart. 2027-01-01: yes, all 22 passed ([#13](https://github.com/kyleroot/karpenter-provider-vultr/issues/13)) |
| O06 | Does a Prometheus scrape the controller through the chart's ServiceMonitor, and through the plain scrape job in [Monitoring](../../docs/monitoring.md)? | With O05: install a Prometheus Operator, set `serviceMonitor.enabled=true`, and query `karpenter_vultr_api_requests_total`. | One node | 2026-12-31: yes, both, with the page as it was; Prometheus Operator v0.96.0, Prometheus v3.17.0, one controller replica. The page's alert rules loaded, ran for an hour and did not fire ([#35](https://github.com/kyleroot/karpenter-provider-vultr/issues/35)) |
| O08 | Does VKE replace a node that stays NotReady inside a pool, and what does Karpenter then see? | Halt a Karpenter node's instance (`POST /v2/instances/{id}/halt`) and watch the pool's `nodes` and the NodeClaim for thirty minutes. | One node for half an hour | 2026-12-30 and 2026-12-31: no. The Node was NotReady after a minute, and in the 30 minutes watched VKE left the pool and the halted instance as they were, and the NodeClaim stayed. The pod got a new node after its five minutes of toleration. On 2026-12-31 the instance was started again afterwards, and its Node was Ready again ([#15](https://github.com/kyleroot/karpenter-provider-vultr/issues/15), [#47](https://github.com/kyleroot/karpenter-provider-vultr/issues/47)) |
| O10 | VKE's system pods without node selectors (`calico-typha`, `snapshot-controller`, `irsa-webhook`) land on Karpenter's nodes and turn "remove an empty node" into "replace it". How often, and is a mitigation worth documenting? | `hack/e2e/record.py report` lists the pods VKE runs on Karpenter's nodes, other than those of DaemonSets. Compare with S08's nodes. | None | 2026-12-30: often. `calico-typha` was on nodes of ten of the suite's scenarios. It asks for 250m CPU and 256Mi with a high priority, which Karpenter does not plan for. On nodes with 1 vCPU (800m to give out) it evicted running pods three times and took the room a waiting pod was to have, so that Karpenter launched more nodes than the pods needed: four for two pods in O23, three for two in O22. 2026-12-31: on nodes of 12 of the suite's scenarios, all with 2 vCPUs or more, and it evicted nothing. Both [documented remedies](../../docs/resources.md#room-for-vkes-own-pods) worked: S09 passed without 1-vCPU plans, and with the room reserved two of four `vc2-1c-2gb` nodes took a `calico-typha` pod beside a pod of 200m, with no eviction and no fifth node ([#83](https://github.com/kyleroot/karpenter-provider-vultr/issues/83)). In `ewr` that day a node with nothing but such a pod was replaced by a cheaper one in the NodePool of another scenario, and both scenarios failed (S03, S09). 2027-01-01: on nodes of 12 scenarios again, and none failed for it. The suite's own NodePool for such pods was asked for one node, at the end |
| O11 | How long do nodes of different plan families take to become Ready? On 2026-11-30: 2m37s (`vhf-1c-2gb`), 3m53s (`vc2-1c-2gb`), 7m16s (`vhp-2c-4gb-amd`), three samples on a cluster minutes old. | `hack/e2e/record.py report` gives each NodeClaim's plan and its time to register and to be Ready; O04 has the wait for the pool's node. S15 adds a `vhf` sample and S02 a `vhp` one. | None | 2026-12-31, more than 50 nodes on v1.36.8 in `ord`: in the two suites registered after 105 to 172 seconds and Ready after 143 to 209, for `vc2` plans of 2 and 4 vCPUs, `vhf-2c-2gb` and `vhp-2c-2gb-amd`, but for four nodes in the second suite: see O37. On 2026-12-30: Ready after 157 to 218 seconds, `vc2-1c-2gb` in the checks by hand 226 to 301 ([#15](https://github.com/kyleroot/karpenter-provider-vultr/issues/15)). 2027-01-01: 168 to 242 seconds, of which 123 to 191 until the node registered; the quickest was the one `vhf-2c-2gb` |
| O12 | Does the suite pass on each Kubernetes minor VKE offers? | [Run C](#c-the-other-kubernetes-versions). | About an hour and a quarter for each minor | v1.36 only ([#9](https://github.com/kyleroot/karpenter-provider-vultr/issues/9)) |
| O21 | Are managed pools and nodes with no NodeClaim collected on a real cluster? | S19 for a pool. For a node: raise the size of one of Karpenter's pools by one with `PATCH`; the extra node goes after some minutes, and the others stay. | With S19 | 2026-12-30: a pool is (S19). A node: not yet tried by itself, but the one VKE put in place of a destroyed instance was collected (O22) |
| O22 | When a node's instance is destroyed in Vultr behind VKE's back, does VKE give the pool a new node, and does Karpenter retire the NodeClaim and leave the pool's other nodes alone? The fake API and an integration spec assume both. | `DELETE /v2/instances/{id}` for a Karpenter node whose pool is `active`; watch `hack/e2e/pools.py --list`, the NodeClaim and the Node for thirty minutes. Tried once on 2026-12-22, on a pool that was stuck pending: the pool stayed, with no node. | One node for half an hour | 2026-12-30 and 2026-12-31: yes, both. VKE had a new instance in the pool within about a minute, and the other nodes stayed. Karpenter retired the NodeClaim after about a minute. The first time it collected the new node; the second time the pod still needed one, and its new NodeClaim took over the node VKE had started |
| O23 | Does VKE ever remove a taint that is not on the pool, or put back a pool taint that was removed by hand? The fake assumes that it only adds the pool's own. | On a Karpenter node: `kubectl taint node <n> e2e-extra=1:NoSchedule`, and `kubectl taint node <n> e2e.karpenter.ksroot.com/test-`; look again after five minutes. Put the NodePool taint back afterwards. | None beyond a running scenario | 2026-12-30: a taint that is not on the pool stayed. A pool taint removed by hand stayed away for the eight minutes in which the pool did not grow, and was back 1 minute 40 seconds after it began to grow. Watch longer to be sure of the first eight minutes |
| O24 | If the controller stops between asking for a node and recording it, is exactly one node launched? | Apply a workload and stop the controller as soon as the node appears in `pools.py --list` (`kubectl -n karpenter scale deploy/karpenter --replicas=0`, or stop it on the workstation); start it again. One new node, one NodeClaim. | One node | 2026-12-31: yes. The controller was killed as the pool appeared, before the NodeClaim had its provider id, and started again after 38 seconds. The NodeClaim took over the node that was there: one pool, one node. On 2026-12-30 the controller had been stopped a moment too late |
| O25 | Does a `LoadBalancer` Service keep working as Karpenter's nodes come and go, and what loses the requests that fail? | See [O25 in detail](#o25-in-detail): two replicas on two nodes, both replaced by drift, with a request every second and the load balancer's instances, the endpoints and the nodes watched beside it. Delete the Service afterwards: a load balancer bills on its own. | Three nodes and one load balancer for about half an hour | 2026-12-31, with two replicas, on ordinary and on private nodes: the pods answered every direct request until they were shut down, and there was no gap between a pod being ready and its node's network. But through the load balancer 42 of 1,588 requests failed, all within 30 seconds of a change to its list of nodes, and none of the 655 others. The list holds every node of the cluster, so nodes of other NodePools count too. See [Operations](../../docs/operations.md#load-balancers) ([#87](https://github.com/kyleroot/karpenter-provider-vultr/issues/87)) |
| O26 | Do the published instructions work as written: [Installation](../../docs/installation.md) step by step, `examples/default.yaml` (with its CPU limit lowered to 8 for the test), and the `e2e` workflow in GitHub Actions? | With O05. The workflow needs the `VULTR_API_KEY` repository secret and has never been started. | With O05 | 2026-12-30: the chart's installation by `up.sh` and `examples/default.yaml` work. The page's own steps one by one, and the workflow, are not yet tried |
| O29 | With `settings.featureGates.nodeOverlay=true`, does an overlay that makes another plan the cheapest change the plan launched, and does the node then stay? Does a resource added by an overlay work with a device plugin that offers it? | `hack/e2e/overlay.sh` (S24, S25), after everything else in the cluster: it restarts the controller twice. | Three nodes, about ten minutes, $0.07 | 2026-12-31: yes to all three. `hack/e2e/overlay.sh` passed in nine minutes, with three nodes ([#49](https://github.com/kyleroot/karpenter-provider-vultr/issues/49)) |
| O30 | Do nodes of the same kind share a pool on a real cluster, and is no pool created while one can grow? | `hack/e2e/pools.py --list` a few times during the suite, and the controller's log afterwards: each "created node pool" is of a kind that had no pool, and the others are "grew node pool". S08 needs its two nodes in one pool. | None | 2026-12-30 and 2026-12-31: yes. In the first suite of 2026-12-31 16 pools were created and 11 times a pool was grown, in the second 13 and 13, and S08 had its two nodes in one pool ([#52](https://github.com/kyleroot/karpenter-provider-vultr/issues/52)) |
| O31 | While a pool grows, do pods on its other nodes stay, and is a new pod held up for more than a moment by the taint that VKE puts back? Does Karpenter launch a node too many because of it? | Hold one node with a running pod, and add a pod every half minute that needs another node of the same plan. No pod is evicted; no more NodeClaims than needed; `karpenter_vultr_node_unregistered_taints_removed_total` rises about once a minute for each node. | Two or three nodes | 2026-12-31, on `vc2-2c-2gb`: no pod was evicted, three pods got three NodeClaims, and each new pod started within seconds of its node being Ready. The same on 2026-12-30 but for `calico-typha`, on plans with 1 vCPU |
| O32 | When a pool is deleted with its last node, does VKE start another instance, as it did for a pool of two? | After the suite and before `down.sh`: `GET /v2/instances` shows no instance besides the system pool's. Look again five minutes later. | None | Pool of two: yes, on 2026-12-26, and still there after 98 seconds. Pool of one: none seen on 2026-12-30, nor on 2026-12-31 after each suite and before the teardown |
| O33 | Do pools made by a version from before 2026-12-26 go on working, and does an earlier version leave shared pools alone after a rollback? | Install the last image from before the change, launch a node, upgrade, launch another of the same plan, delete both; then the other way round. | Three or four nodes for an hour | Upgrade: covered by unit tests. Rollback: from the code only |
| O34 | What does a pool list while VKE recycles one of its nodes, and does the replacement survive without being handed out twice? | Recycle one node of a pool of two through the Console or the API, and watch `pools.py --list`, the NodeClaims and the Nodes for thirty minutes. Expected: one node over the size for some minutes, the old NodeClaim retired, and the new node used or collected. | Three nodes for an hour | Not yet observed; the fake follows Vultr's documentation (read 2026-12-26) |
| O35 | With `poolReusePremiumPercent` set, does a pod for which a slightly cheaper plan would do get a node in the existing pool, and does the node then stay? | A NodeClass with a premium that covers the difference between two plans; a NodePool that allows only the more expensive one, and one pod; then allow both, and add a second pod. One pool of two nodes, and no replacement in the next half hour. | Two nodes for an hour | Not yet run: covered against the fake API |
| O37 | Why did two nodes take more than ten minutes to register on 2026-12-30 (618 and 677 seconds, against about three minutes for the others)? Each was the next node of a pool in which an instance had just been halted (O08) or destroyed (O22). | Neither the controller nor VKE's listing held them up: the kubelet first started after ten minutes. They were also the last two nodes of the run, so it may have been the hour and not the pool. Repeat O08 and O22, with a node in an untouched pool at the same time, and look at the new instance in the Console and at its Node's events while it takes its time. | With O08 and O22 | 2026-12-31: seen again, and it is not the pool. In the second suite 4 of 26 nodes registered late: after 222, 448, 448 and 783 seconds, the others after 125 to 163. Three of the four were the first node of a new pool, and no instance had been destroyed or halted in the pool of the fourth. VKE listed each within 5 seconds of the request, and the kubelet first started just before the node registered, so the time went by between the instance's creation and its kubelet. In the first suite no node was late. Nodes launched after O22 took 249 and 271 seconds, after O08 no longer than others. 2026-12-31 in `ewr`: explained for one node, of 328 seconds, from its journal. Ubuntu's `apt-daily-upgrade` started by itself 41 seconds after the start of the boot and held the package lock for 118 seconds; VKE's set-up, which installs `dnsmasq-base`, failed on the lock and started over, twice. On purpose: 305 seconds with an upgrade started during set-up, against 174 to 181 for three nodes launched within some minutes of it. With the timers masked by `userData`, 181 seconds and no upgrade. See [Nodes that join late](../../docs/operations.md#nodes-that-join-late). A `vc2-6c-16gb` took 268 seconds without any upgrade: its instance was up only after 109 seconds, and its set-up was slower too ([#86](https://github.com/kyleroot/karpenter-provider-vultr/issues/86)) |
| O38 | Does the test cluster work with private nodes: a network of its own, a NAT Gateway, and a system node without a public address? Does the controller reach the Vultr API with only the gateway's address admitted, do Karpenter's ordinary nodes join in the same cluster, and does a `LoadBalancer` Service reach pods on private nodes? What does the gateway cost, and does teardown remove it? | The next run, as `up.sh` now makes the cluster (`E2E_PRIVATE_NODES`). S16 for a private Karpenter node, with O02; O25 with `vpcOnly: true` for the Service. After `down.sh`: no gateway and no network with the cluster's name. | The gateway, by the hour, on top of the run | 2026-12-31: yes. Terraform made the network, the gateway (in 1 minute 33 seconds) and the cluster at the first try, and the system node had no public IPv4 address. The controller worked for the whole run with only the gateway's address admitted, over IPv4. Karpenter's ordinary nodes joined in the same cluster, and a `LoadBalancer` Service reached pods on private nodes (O25). The API states $20 a month. Teardown removed the gateway and the network, at the second try: see T01. Private nodes have a public IPv6 address: see O40 |
| O39 | Does the suite pass with two replicas of the controller, the chart's default? Do both become ready on different nodes, with one leader, and does the other take over when the leader's pod is deleted during a launch, with one node launched? | The whole suite on a cluster with two system nodes and `replicas=2`. `hack/e2e/up.sh` sets one replica at present, and needs a setting for this first. [Beta](../../policies/releases.md#beta) asks for one clean run like this. | A second system node for the length of the run | Not yet run. `make chart-test` runs two replicas on a local cluster, without launching a node |
| O40 | Can a private node be reached from the internet on its public IPv6 address? | From a machine with IPv6 that is not at Vultr, on a node of a `vpcOnly` NodeClass, on an ordinary node in the same VPC, and on a private node with the `userData` in [Private nodes](../../docs/resources.md#private-nodes). Take the address from `ip -6 addr` on the node: VKE lists another. | Three nodes for a few minutes | 2026-12-31, on VKE's own pools in a cluster made for it: only by ping. No TCP or UDP packet arrived, on 320 and 8 ports, neither on a private node nor on the address that an ordinary node has from the same network. The outside machine was at another Vultr site. The first `userData` stopped working after a restart of the node; the one now in the documentation was tried on a running node and held through a restart. The same day in `ewr`, as `userData` on a node that Karpenter launched: no public IPv6 address three minutes after the start, nor after a restart. On the own public addresses of the ordinary node in `ord`, SSH and a NodePort answered until the VKE firewall had rules. Open: a machine that is not at Vultr, and a `LoadBalancer` Service behind the rules of the VKE firewall |

### O25 in detail

On 2026-12-30 the Service had one pod, with `terminationGracePeriodSeconds: 0` and no readiness probe, and a request went out every 5 seconds. So most of the loss was the pod moving, and what else there was could not be told apart ([design notes](../../docs/design.md)). This is what was done instead on 2026-12-31, and how to do it again. The answer is under O25: the load balancer's list of nodes.

**The workload.** A NodePool of its own on a plan with 2 vCPUs (see O10), and a Deployment of two replicas of `registry.k8s.io/e2e-test-images/agnhost:2.68.0` with `netexec --http-port=8080 --delay-shutdown=15`:

- required anti-affinity (`requiredDuringSchedulingIgnoredDuringExecution`) by `kubernetes.io/hostname`, so that each has a node of its own;
- a termination grace period of 30 seconds, and a readiness probe on `/healthz` every 2 seconds;
- a PodDisruptionBudget with `minAvailable: 1`;
- a Service of type `LoadBalancer` with the default `externalTrafficPolicy`.

**Watch**, each in a file of its own and with the time on every line, from two minutes before the drift until five minutes after the second node is replaced:

1. Through the load balancer, every second, each request in the background so that a slow one does not hold up the next. `/hostname` answers with the pod's name:

   ```sh
   while sleep 1; do
     ( t=$(date -u +%T.%3N); echo "$t $(curl -s -m 5 -w ' %{http_code} %{time_connect} %{time_total} %{errormsg}' "http://$ip/hostname")" >> lb.log ) &
   done
   ```

2. Past the load balancer: the same request from a pod on the system node to each new pod's own address, from the moment it has one.
3. The Nodes (`kubectl get nodes -w -o json --output-watch-events`), for the times of `Ready`, `CalicoIsUp` and the label `node.kubernetes.io/exclude-from-external-load-balancers`.
4. The Service's EndpointSlices and the pods, with `-w`. Neither these nor the label in 3 carry a time, so pass the output of 3 and 4 through `while IFS= read -r l; do echo "$(date -u +%T.%3N) $l"; done`.
5. The load balancer's `instances` (`GET /v2/load-balancers/{id}`), every 5 seconds.

Then change a label in the NodePool's template, and let Karpenter replace both nodes.

**What the answer means:**

| Failed requests fall | Then |
|---|---|
| Nowhere | One replica was the whole reason. Say so in [Operations](../../docs/operations.md) |
| Between a new pod being ready and `CalicoIsUp` on its node, and the requests of 2 to that pod fail as well | The node takes pods before its network is up. The provider could keep its `unregistered` taint on a new node until `NetworkUnavailable` is `False`, which by the code of Karpenter 1.16 also holds back its eviction. It needs a time limit, for a network that never reports. That makes every new node 14 to 38 seconds later (2026-12-30), so it needs this evidence first |
| After an old node's instance is deleted, while it is still among the load balancer's `instances` | The load balancer is behind. The label is set when the drain begins, so note how long the removal took |
| While the old pod is shutting down | The workload's grace period, or the time endpoints take to be updated |

### Not in the next run without a decision

Each of these costs noticeably more or carries more risk, and waits for the owner to ask for it.

| Id | Question | Why it waits |
|---|---|---|
| O13 | The largest number of node pools a cluster accepts, and of nodes in a pool, and the errors when they are passed. Sixty pools were accepted on 2026-11-30. | [Run D](#d-the-limits): needs well over sixty nodes at once ([#15](https://github.com/kyleroot/karpenter-provider-vultr/issues/15)) |
| O14 | The account's instance limit and its error body. | [Run D](#d-the-limits): has to exhaust the account's limit ([#15](https://github.com/kyleroot/karpenter-provider-vultr/issues/15)) |
| O15 | What VKE sets for `vke.vultr.com/gpu` on a GPU plan, whether `nvidia.com/gpu` appears without installing anything, and whether GPU plans work as VKE workers at all. | [Run A](#a-one-gpu-node), step "record what VKE gives a GPU node" of S23. GPU plans are dearer by the hour, and are off by default ([#19](https://github.com/kyleroot/karpenter-provider-vultr/issues/19), [#16](https://github.com/kyleroot/karpenter-provider-vultr/issues/16)). **2026-12-31** (v1.36.8, `ewr`), in part: VKE took `vcg-a16-6c-60g-16vram` for a node pool, the instance was running within a minute, and VKE installed NVIDIA's GPU operator in the cluster by itself. But no node had registered after 15 minutes, when Karpenter gives up, and the instance was deleted. Whether it would have joined later is not known, and so neither is the label nor the resource |
| O16 | A VKE cluster upgrade with Karpenter's nodes in place. | [Run E](#e-a-cluster-upgrade), on the v1.35 cluster of run C ([#10](https://github.com/kyleroot/karpenter-provider-vultr/issues/10)) |
| O27 | Do the [guides](../../docs/guides/_index.md) work as written? Apply each one's manifests in turn and do what the page says; take the "not yet tested live" line off a guide that held. | A few nodes for an hour or so, on top of the suite ([#36](https://github.com/kyleroot/karpenter-provider-vultr/issues/36)) |
| O28 | Does a node of each family and size match what the provider predicts for it? | [Run B](#b-one-plan-of-each-family-and-size) ([#15](https://github.com/kyleroot/karpenter-provider-vultr/issues/15), [#19](https://github.com/kyleroot/karpenter-provider-vultr/issues/19)) |
| O36 | With `settings.featureGates.nodeRepair=true`, is a node that stays NotReady replaced after thirty minutes, once, and does VKE agree to delete it? Can their shared pool grow meanwhile, or is a second pool made for the replacement? | VKE left such a node alone in O08 on 2026-12-30. Halt the instance of a Karpenter node that runs a pod, as in O08, and watch the NodeClaims, the events and the pool's `nodes`. Two nodes for about an hour. **2026-12-31** (v1.36.8, `ewr`): yes, once, 30 minutes after the node became NotReady, and VKE deleted the halted instance at once. After five minutes the pod had been moved off the node, and the shared pool grew from two to three nodes for it ([#47](https://github.com/kyleroot/karpenter-provider-vultr/issues/47)) |

### What a run cannot produce at will

These depend on Vultr's state and cannot be brought about by a test. A run notes them if they happen.

- A plan out of stock in the region at launch (the provider then avoids it for three minutes). Covered by unit and integration tests against recorded responses.
- A plan that runs out while a node pool of it grows ([#52](https://github.com/kyleroot/karpenter-provider-vultr/issues/52)). It has not been seen on VKE, so it is not known whether VKE refuses the resize, and in which words, or accepts it and lists no node or one that stays pending. Each of these is covered against the simulated API, by unit tests, a state-machine property and an integration spec in which the pod moves to another plan. If it happens, keep VKE's answer, the pool's `nodes` and `node_quantity`, and the log line "nodes that did not come".
- A pool that never becomes active, and its `NodePoolStuckPending` event ([#18](https://github.com/kyleroot/karpenter-provider-vultr/issues/18)). Covered by a state-machine property.
- An `active` pool that VKE keeps refusing to delete, and its `NodePoolDeletionRefused` event ([#18](https://github.com/kyleroot/karpenter-provider-vultr/issues/18)). The refusal was seen on 2026-12-22; whether it can last is not known. Covered by a state-machine property and an integration spec.
- Rate limiting (429) and server errors from the Vultr API. Covered by unit tests; O04 shows whether any occurred.

## Further runs

Proposed on 2026-12-25. A ran on 2026-12-31 and did not get as far as a node; the others have not run. The owner chose the scope of B that day, which is not an agreement to run it. Each needs the owner's agreement of its own, and [Before the run](#before-the-run) holds for each. One cluster at a time, torn down before the next.

**Order:** the run above on v1.36, with A at its end; then C, with E on its last cluster, B and D. Each is worth less if the one before it failed, and D comes last because it fills the account.

| Run | What | Extra time | Expected | If something goes wrong |
|---|---|---|---|---|
| A | One GPU node | 30 to 45 minutes | $0.54 | $1.00 if it passes an hour; $12 if the node cannot be deleted for a day |
| C | v1.35 and v1.37 | 2.5 hours | $0.90 | $8 for a cluster left up for a day |
| E | Two upgrades of one cluster, from v1.35 to v1.37 | 3.5 hours | $1.07 | $14 for a cluster that is stuck for a day |
| B | 27 plans, one of each family and size up to $1 an hour | 2.5 hours | $6.55 | $13 if every node passes an hour; $24 for the dearest node left up for a day |
| D | The limits, with at most 120 nodes | 2 hours | $3.50 | $41 for 120 nodes left up for a day |

The arithmetic is in each section. Prices are those of `GET /v2/plans` on 2026-12-25. Every started hour is counted as a whole one, which is an assumption: the pages of Vultr's documentation read that day say that a destroyed instance costs nothing and a stopped one costs the same as a running one, and do not say how part of an hour is billed. The system node is $0.027 an hour, and the NAT Gateway $0.03 (the price the maintainer gave on 2026-12-31). Times are estimates from the four to seven minutes a node took to register.

### A: one GPU node

`hack/e2e/gpu.sh` on a cluster that `up.sh` made, with `E2E_GPU_MAX_COST=1`. It stops before launching anything if the plan is out of stock or two hours of it cost more than that; it turns the GPU families on in the controller only for the test; and whatever happens it removes the node, and says so loudly if a GPU pool is left. S23 starts without a GPU node, and checks that an ordinary pod does not cause one; that a pod asking for `nvidia.com/gpu` gets one, runs there and sees the GPU; that Karpenter's estimate of the node holds; and that the node goes with the pod.

- **Plan:** `vcg-a16-6c-60g-16vram`, one NVIDIA A16 GPU, $0.471 an hour: the cheapest GPU plan. On 2026-12-25 it was in stock in nine regions, `ewr` among them; a few minutes earlier `ewr` had none. No L40S, A100, H100, B200 or AMD plan was in stock in any region. If it is gone when the run comes, `hack/e2e/survey.py --plans vcg-a16-6c-60g-16vram --regions` says where it is, and the choice is to skip A or to make the whole cluster there (`E2E_REGION`). A second cluster only for A would add about 25 minutes and $0.05.
- **Cost:** 1 × $0.471 + about $0.04 for the ordinary and the system node + $0.03 for the gateway = $0.54. A day: 24 × ($0.471 + $0.03) = $12.
- **Tried on 2026-12-31** in `ewr`: VKE accepts the plan, but the node did not register in 15 minutes (O15). Karpenter 1.16 has no setting for that time. **Before trying again**, make a node pool of this plan directly through the Vultr API, without Karpenter's label, and see whether its node joins and when. That is one more hour of the plan.
- **Not known:** how long the node takes to join, and whether `nvidia.com/gpu` appears by itself. VKE's changelog says of v1.28.9 (2024-05-14) that it uses the "GPU Operator for Nvidia package management", but not whether the user installs it; on 2026-12-31 VKE installed it by itself (O15). S23 waits ten minutes and prints what it finds. If the resource does not appear, S23 fails there, removes the node, and the answer is recorded; trying again with NVIDIA's operator installed is a second launch.
- **Not covered:** more than one GPU, other models, AMD, sharing a GPU, and a cluster upgrade with GPU nodes. Selecting a node by plan or family is covered offline.

### B: one plan of each family and size

Launch each of 27 plans once and compare the node with the provider's prediction: labels, CPU, memory, disk, allocatable, time to Ready. The owner chose this scope on 2026-12-25 from the table below.

```sh
E2E_SURVEY_MAX_COST=10 E2E_SURVEY_DRY_RUN=1 hack/e2e/survey.sh   # the plans and the cost; creates nothing
E2E_SURVEY_MAX_COST=10 hack/e2e/survey.sh                        # spends money
```

On 2026-12-25 Vultr lists 158 plans, of which:

| Family | Listed | The provider can offer | In stock somewhere | An hour of each in stock | Note |
|---|---|---|---|---|---|
| vc2 | 12 | 8 | 8 | $1.76 | The other 4 have less than 2 GB, too little for VKE |
| vhf | 10 | 9 | 9 | $1.52 | The same, 1 plan |
| vhp | 16 | 14 | 14 | $1.14 | The same, 2 plans |
| voc | 51 | 51 | 51 | $45.10 | Up to $5.26 an hour each |
| **Together** | 89 | **82** | **82** | **$49.52** | All 82 were in stock at once in `waw`, `mad` and `bom` |
| `vdm`, `vcg` (GPU) | 15 | 14, if allowed | 3 | $3.12 | All three in `lhr`. The other 11 cost $1.67 to $67.92 an hour; one of the 15 cannot be deployed on demand |
| vx1 | 54 | 0 | not checked | | Boot from block storage, which the provider does not offer. Whether VKE takes them is not documented |

Vultr's API does not say which plans VKE takes. Its documentation names regular, high frequency, high performance and optimized plans for node pools, and at least 2 GB of memory; it is silent on GPU, `vx1` and bare metal plans. The bare metal list is a separate one, which the provider does not read.

| Scope | Plans | Nodes' cost | Time, three at a time | Would miss |
|---|---|---|---|---|
| **One of each family and vCPU count, up to $1 an hour (chosen)** | 27 | $6.38 | 1 h 50 | Plans that differ only in memory or disk, and `voc` above $1 an hour. The predictions are formulas in vCPU, memory and disk, so a wrong one shows on any size step |
| Every plan up to $1 an hour | 66 | $16.95 | 4 h 25 | The 16 largest `voc` plans |
| Every ordinary plan | 82 | $49.52 | 5 h 30 | GPU plans |
| The three GPU plans in stock, in `lhr` | 3 | $3.12 | 15 minutes | The 11 out of stock; needs A to have passed |

Time is 12 minutes a plan, divided by three. Expected cost is the nodes plus three hours of the system node and the gateway: $6.38 + $0.08 + $0.09 = $6.55. Worst: every node in its second hour, 2 × $6.38 = $12.76; the dearest of the 27 and the gateway for a day, 24 × ($0.986 + $0.03) = $24. For every ordinary plan that is $99, and 24 × ($5.26 + $0.03) = $127.

`survey.sh` makes a cluster of its own, with a name and a state directory apart from the suite's, runs `hack/e2e/survey-run.py` on it and destroys it whatever happens. **Both were written on 2026-12-25 and have been tried only against stand-ins** (`make test-scripts`). What they hold to:

- **Money.** Nothing starts without a choice of plans and a ceiling. Before each launch the price and the stock are read again, and the launch is made only if what is spent, the most the running nodes can still cost, and the most the new one can cost stay under the ceiling together. The ceiling covers the surveyed nodes, not the system node ($0.027 an hour) nor the NAT Gateway ($0.03), and it cannot hold for a node that Vultr does not delete.
- **Size.** Three nodes at a time, in one region (`waw` unless `E2E_REGION` says otherwise). GPU plans are never launched.
- **Time.** Five minutes for the node pool to be made, 20 for the node to be ready, 15 for it to go. Three nodes in a row that are never ready, or one that does not go, end the launching.
- **Results.** One line for each plan, on disk before the launch and again when the plan has ended. Started again, the survey skips every plan that was launched and paid for, and counts what it cost. A plan out of stock or refused is recorded as not tested, and is tried again. `survey-run.py report` prints the comparison.
- **The end.** The nodes are removed after an error or an interruption too. Then Vultr and the cluster are both asked whether anything is left; no answer is not taken for a no. Last, `down.sh` runs.

**Whose labels:** when a node registers, Karpenter writes the labels it predicted onto it, so the label alone does not show what VKE did. The survey reads from the node's managed fields who set each one. That Kubernetes records it so is covered by an integration spec; which name VKE writes under has not been seen.

It is a run of its own, not part of [#20](https://github.com/kyleroot/karpenter-provider-vultr/issues/20): the suite's question is whether the provider works, and this one's is whether a table is right.

### C: the other Kubernetes versions

VKE offered v1.35.12, v1.36.8 and v1.37.4 on 2026-12-25: the minors the integration suite runs on, and all within the 1.32 to 1.37 that Karpenter 1.16 supports. The full suite stays on v1.36. For each of the other two:

```sh
E2E_KUBERNETES=v1.35 hack/e2e/up.sh
make e2e E2E_SELECTOR=versions=true
hack/e2e/down.sh
```

`versions=true` selects S01, S03, S07, S15, S17, S18 and S21: a node joining and leaving, taints, a volume, VKE's labels, a reboot, `userData`, and the kubelet's reservations. Those meet the node image, the kubelet, the CSI driver and the chart's permissions, which can differ by version. Consolidation, drift, expiry and limits are Karpenter's own logic against the Kubernetes API, and the integration suite runs them on each minor on every push. The full suite on both would take about two hours more, for perhaps $2; the clean runs that [beta](../../policies/releases.md#beta) asks for need the full suite on each version.

**Cost:** for each version, two hours of the system node (2 × $0.027) and of the gateway (2 × $0.03), and about ten small nodes for a started hour each (10 × $0.033 at most) = $0.45. A cluster with ten nodes left for a day: 24 × ($0.027 + $0.03 + 10 × $0.027) = $8.

If [run E](#e-a-cluster-upgrade) is agreed to as well, take v1.37 first and v1.35 second, and leave out `down.sh` after v1.35: E goes on with that cluster.

### E: a cluster upgrade

Written on 2026-12-30 for O16 ([#10](https://github.com/kyleroot/karpenter-provider-vultr/issues/10)); not yet run. It upgrades one cluster twice while Karpenter's nodes run pods: from v1.35 to v1.36, where every budget lets pods move, and from v1.36 to v1.37, where one budget lets none move. An upgrade cannot be undone, so nothing else can be tested on that cluster afterwards.

**What is known.** Vultr's [upgrade guide](https://docs.vultr.com/products/compute/kubernetes/management/upgrade) (read 2026-12-30) says that VKE replaces the worker nodes during an upgrade, that their addresses change and their data is lost, and that it can take several minutes. A [support page](https://docs.vultr.com/support/products/compute/kubernetes/how-does-vultr-kubernetes-engine-cluster-handle-upgrades) (read the same day) says that the user has to upgrade the worker nodes. Neither describes the order, draining, or what happens when an upgrade fails. The [changelog](https://docs.vultr.com/products/compute/kubernetes/changelog) has "Adjust PDB check during cluster upgrades" for v1.35.5+2 and v1.36.1+2 (2026-06-25). On 2026-12-30 the API offered v1.37.4+1, and nothing else, to a cluster on v1.36.8+1 in `ewr`. Its node pool had a field `allow_forced_replacement`, which was `false`. What it does was not found in the pages read, nor in Vultr's Go client, Terraform documentation or command-line reference. By its name it may decide question c. The provider does not set it; the report shows it for each pool.

**What it is to answer**

| | Question | Read from |
|---|---|---|
| a | Does VKE replace the worker nodes, in every pool, Karpenter's too? In which order, how many at a time, and is the new node there before the old one goes? | The report: instances and pool sizes |
| b | Are nodes cordoned and drained first? Does VKE keep to a budget of one pod at a time? | The report: `cordoned`, and the worst count of ready pods of `e2e-upgrade`; the events |
| c | What does VKE do about a budget that allows none: refuse to start, wait, or go on after a time? | The second upgrade |
| d | Does anything of Karpenter's hold VKE back? The NodePool has a disruption budget of 0, and one pod has `karpenter.sh/do-not-disrupt` | The report: when the node of `e2e-upgrade-held` goes in the first upgrade |
| e | Does Karpenter take on the nodes that VKE puts in place, or launch its own beside them? Does its garbage collection remove one that VKE still needs? | The report: NodeClaims made, instances at most; the controller's log |
| f | Which version does a node get that Karpenter launches in the middle of an upgrade? | Step 6 |
| g | How long do the API server and the controller stay away? The controller's own node is replaced too, and there is one replica | The report: times without an answer; gaps in the controller's log |
| h | Do the pools keep their ids, labels and taints, and the cluster its address? | `pools.py --list` before and after; whether the kubeconfig still works |

**Before it.** Run C has passed on v1.37 and then on v1.35. If v1.37 failed, make the first upgrade only. `pools.py --list` shows no managed pool. The cluster has private nodes (`up.sh`'s default): with `E2E_PRIVATE_NODES=false` the controller would come back from an address that the API key's access control list does not have. Do not run `up.sh` again after an upgrade, since Terraform would try to go back to the old version.

**Order.** `E2E_LABEL` and `E2E_STATE_DIR` are set as for `up.sh`; `<state dir>` is the latter.

| Step | What | Time |
|---|---|---|
| 1 | `hack/e2e/upgrade.py targets`. The first target is the v1.36 version it lists. If it lists only v1.37, make one upgrade, to that, without the budget of step 5; question c then stays open | 1 minute |
| 2 | `kubectl apply -f test/e2e/upgrade/nodepool.yaml -f test/e2e/upgrade/workload.yaml`, and wait until all four pods are ready: three nodes in one pool, one in another. Save the metrics and `pools.py --list`. Start the two loops [below](#what-to-keep-from-it) | 10 minutes |
| 3 | `hack/e2e/upgrade.py watch <state dir>/upgrade-1.jsonl --target <version> &`, and then `hack/e2e/upgrade.py start <version>`. Change nothing until the watch ends. It ends by itself 15 minutes after the last change, or after an hour and a half | Up to 1.5 hours |
| 4 | `hack/e2e/upgrade.py report <state dir>/upgrade-1.jsonl`, `pools.py --list`, the metrics. Then `make e2e E2E_SELECTOR=smoke=true` (S01). If the first upgrade did not pass, stop here and go to step 8 | 15 minutes |
| 5 | `kubectl apply -f test/e2e/upgrade/budget-none.yaml`. Then as step 3, with the v1.37 version that `targets` lists now, `upgrade-2.jsonl` and `--limit 7200`. If VKE refuses to start, that is the answer to c: note what it said, delete the budget, and start again | Up to 2 hours, with 6 and 7 |
| 6 | Once a node has been replaced, or ten minutes after the start: `kubectl scale deployment e2e-upgrade --replicas=4`, for a new node in the middle of the upgrade | |
| 7 | 45 minutes after the start, if the held pod has not moved: `kubectl delete pdb e2e-upgrade-held`, and note the time. Then as step 4 | |
| 8 | Stop the loops, then `hack/e2e/down.sh`, and step 3 of [Before the run](#before-the-run) again | 15 minutes |
| 9 | Write the results here, in [Operations](../../docs/operations.md#upgrading-the-clusters-kubernetes-version), in [Compatibility](../../docs/compatibility.md) and on issues #10 and #51 | |

#### What to keep from it

The controller's log goes with its node, and events are kept for a short time only. Each loop starts again after the API server or the controller has been away, and every five minutes in case a connection has gone silent. So lines appear twice (`sort -u` helps), and what a pod wrote in its last seconds can be missing.

```sh
while :; do timeout 300 kubectl -n karpenter logs deploy/karpenter --follow --timestamps --since=310s; sleep 5; done >> <state dir>/upgrade-controller.log 2>&1 &
while :; do timeout 300 kubectl get events -A --watch -o wide; sleep 5; done >> <state dir>/upgrade-events.log 2>&1 &
```

The controller's metrics start at zero with each new pod, so the counts from before its node was replaced are lost. The log has the changes it asked of VKE.

#### What counts as a pass

Each upgrade is judged by itself; for the second, from the moment the budget is deleted. It passes if:

1. `upgrade.py watch` ends with status 0. That means: the cluster is active on the new version; every pool is active with as many nodes as its size; every instance has one Node, which is Ready, not cordoned and on the new version; every instance of Karpenter's has one NodeClaim, and the reverse; all pods are ready; and for 15 minutes no instance or NodeClaim came or went.
2. There are as many nodes as the pods need: four, or five after step 6, besides the system node. More would stay, since the NodePool's budget keeps Karpenter from removing them, and would be a finding about e.
3. In the controller's log, the provider removed no node that had a running pod, and no pool that was in use, and VKE's answers hold no server error that lasted.
4. S01 passes afterwards.

The answers to a to h are recorded and not judged. If VKE leaves the worker nodes on the old version, as the support page says, `watch` ends with status 1 and names each such node. That is an answer and not a fault of the provider: go to step 8, since a second upgrade would add nothing.

**What the answers decide** for [#51](https://github.com/kyleroot/karpenter-provider-vultr/issues/51), replacing nodes through drift on the version:

| Seen | Then |
|---|---|
| VKE replaces every node, whatever Karpenter's settings say | Nothing is left for drift: close #51 with that finding |
| VKE replaces them, but waits for PodDisruptionBudgets | Document budgets as the way to slow an upgrade; drift is probably not needed |
| VKE leaves Karpenter's nodes on the old version | Drift is needed, or a documented way to replace them by hand |
| Karpenter and VKE work against each other (e) | A fault, with an issue of its own and a test against the fake, which learns what VKE did |

**Risks.** An upgrade that does not end may keep the cluster from being deleted, as a pending pool does. At the limit of a step: save the report; delete the budgets and both Deployments, so that nothing holds a node; watch for half an hour more; then run `down.sh`. If VKE refuses to delete the cluster, `down.sh` removes the active pools and names what is left, and only Vultr support can go further.

**Cost.** Every started hour of a node is counted as a whole one, at the prices of `GET /v2/plans` on 2026-12-30. The four nodes are $0.088 an hour (3 × $0.021 and $0.025), the system node $0.027.

| | |
|---|---|
| The four nodes and the system node, four started hours | 4 × $0.115 = $0.46 |
| All five replaced twice, each a new started hour | 2 × $0.115 = $0.23 |
| Four nodes too many in each upgrade, if Karpenter launches beside VKE | 2 × 4 × $0.025 = $0.20 |
| Step 6 and S01 | 3 × $0.021 = $0.06 |
| The NAT Gateway, four started hours | 4 × $0.03 = $0.12 |
| **Together** | **$1.07** |

Stuck for a day: Karpenter's limit is ten nodes, and with as many again from VKE, two system nodes and the gateway that is 24 × (20 × $0.025 + 2 × $0.027 + $0.03) = $14. On a cluster of its own instead of run C's, add half an hour and about $0.10.

### D: the limits

Only after the run above has passed, with nothing else on the account. What Vultr answers at a limit has never been seen, so the first aim is to record the answers (O13, O14), and the second to see that nothing runs away.

| Limit | Value | How to reach it |
|---|---|---|
| Instances in the account | In the Console under Billing, Limits. Not in the API | Pools of `vc2-1c-2gb`, $0.014 an hour, one at a time, until one is refused |
| Monthly cost of the account's instances | The same page | The same ramp may meet it first. Cheaper, if the Console shows that less is left than a plan costs in a month: ask for that one plan. If it is not refused after all, it costs an hour of the plan |
| Nodes in a pool | Not documented | The same ramp: all its nodes are of one kind and go into one pool |
| Node pools in a cluster | Not documented; above 60 (2026-11-30) | Not by this ramp, since the nodes share a pool. It would need a NodePool with a taint of its own for each pool. Not part of this run, since the provider has far fewer pools than nodes since 2026-12-26. [Beta](../../policies/releases.md#beta) asks for it, and it has no plan yet |
| Requests to the API | Not documented as a number | Not to be provoked. The client keeps to its own limit and waits on a 429; unit tests cover it |

**How:** one NodePool that allows only `vc2-1c-2gb`, so that a refusal cannot send Karpenter to dearer plans, with a CPU limit equal to the most nodes the run may have (at most 120); one Deployment whose pods refuse to share a node, scaled up by ten at a time. At the first refusal, save the controller's log, which holds Vultr's answer, and leave it for fifteen minutes. Then remove ten pods.

**Right behaviour:** the NodeClaims that were refused say so; the number of requests stays low; no pool and no node is left without a NodeClaim; nodes already there are untouched; and when there is room again, waiting pods get nodes. From the code: if VKE refuses to grow the pool, the provider leaves that pool for ten minutes and tries to create another. A refusal it does not know sets `NodePoolCreationFailed` on the NodeClaim, Karpenter tries again with growing pauses, and after five minutes gives the NodeClaim up and makes another while the pod still waits. A property covers the provider's part, for any answer. Two things may need changing once the answers are known: the NodeClaim does not say what Vultr answered, only the log does; and if a limit is answered with 422 "Invalid NodePool plan", the provider would take the plan for sold out.

**Risks:** while it lasts nothing else can be created on the account; removing needs no room, so teardown is not blocked. A pool can only be deleted once it is active, so with many nodes `down.sh` needs longer: set `E2E_DRAIN_LIMIT=2700`.

**Cost:** 120 × $0.014 = $1.68 an hour, two hours $3.36, the system node $0.05 and the gateway $0.06. A day: 24 × ($1.68 + $0.03) = $41. If the account's own limit is lower, less.

## Bring-up and teardown

Both were changed after the run of 2026-12-22, and `down.sh` again on 2026-12-24 to remove volumes and load balancers before the cluster. The run of 2026-12-30 was their first real use.

| Id | Check | Last result |
|---|---|---|
| T01 | `hack/e2e/down.sh` removes Karpenter's nodes, destroys the cluster and leaves the account empty. | Passed (2026-12-31), in 40 seconds, with nothing left of the run. `terraform destroy` itself failed: the NAT Gateway cannot be removed while the instances behind it are still going (422 `please remove all VPC-only instances from this network first`). `down.sh` then reports a failed destroy, removes the gateway and the network at its second try, and ends without an error. Not passed on 2026-12-22, when a pool that never became active blocked the cluster's deletion |
| T02 | If a NodeClaim does not go, `down.sh` names it and the node pools in the way; if the destroy fails, the kubeconfig is still there. | In part (2026-12-31): the destroy failed over the gateway, and the kubeconfig was put back. A NodeClaim that does not go: not yet seen |
| T03 | `hack/cleanup-account.py --everything` lists nothing afterwards: no cluster, instance, volume, load balancer or VPC. If a cluster cannot be deleted, its active pools are gone, the output names what is left, and `down.sh` exits with an error. | Passed (2026-12-31): it listed only the cluster of 2026-12-22, its node pool and its network. A deletion that is refused for good: not yet seen since the script was written |
| T04 | `hack/e2e/up.sh` waits for the system node pool to be `active` before it uses the cluster. Note how long `terraform apply` took, and how long the pool took after it: the limits (30 and 15 minutes) are not based on a measured bring-up. | Passed (2026-12-31): bring-up took ten minutes in all, with the network and the gateway. On 2026-12-30 `terraform apply` took 5 minutes 23 seconds, and the pool was active at once. About 17 and 10 minutes on 2026-12-26 |
| T05 | `hack/e2e/down.sh` removes the network that VKE made for the cluster, `VKE-Network-` and the cluster's id, and no other. | Passed (2026-12-30, 2026-12-31). The first time it was removed at the second try, after a 400 because the instances were still attached. The network of the other cluster stayed |

A pool that stays pending is reported after half an hour by a `NodePoolStuckPending` event on its NodeClaim ([#18](https://github.com/kyleroot/karpenter-provider-vultr/issues/18)). If that happens during a run, note the pool, its plan and the times: the half hour is a guess from two pools.

## Coverage

What the provider does, and where each thing is tested. "Lower layers" are the unit, property, fuzz and integration tests, which run on every push. A gap is said plainly.

| What | Lower layers | Live |
|---|---|---|
| Launch the cheapest plan that fits; bigger pods, bigger plans; packing | Properties in `pkg/cloudprovider`; integration "Provisioning" | S01, S04 |
| NodePool requirements and node selectors on the provider's labels | Integration "Provisioning" | S02 |
| Taints from the NodePool; startup taints | Unit; integration "Registration on VKE" | S03 |
| Paying more to reuse a pool: the limit, and that consolidation agrees | Unit and property in `pkg/cloudprovider`; integration "Pool reuse premium" and "Consolidation" | O35 |
| Sharing pools: growing one before creating another, batches, restarts | Unit and state machine in `pkg/providers/instance/vke`; integration "Provisioning" | S08, O24, O30, O34 |
| Pools made by earlier versions | Unit in `pkg/providers/instance/vke` | O33 |
| Registration, and VKE putting pool taints back | `pkg/controllers/node`; integration "Registration on VKE" | S01, S17, O23, O31 |
| Labels VKE sets, and DaemonSet sizing | Properties in `pkg/providers/instancetype`; integration "Limits, daemons and storage" | S15, S16, S21, O02; O15; GPU plans S23 |
| Allocatable estimates and the `kubelet` field | Properties in `pkg/providers/instancetype`, with values measured on 2026-11-30 | O17, O28 |
| NodeOverlays: prices and added resources, with the gate on and off | Unit and property in `pkg/cloudprovider`; integration "Node overlays" and "Live overlay scenarios"; the gate and the permissions in `make chart-test` | S24, S25, O29 |
| GPU plans: how many GPUs, launched only for pods that ask | Unit, property and fuzz in `pkg/vultr`; integration "GPU plans", with S23's manifests | S23, O15 |
| Ephemeral storage | Integration | S05 |
| The capacity-type warning | `pkg/controllers/nodepool` | S06 |
| Block storage volumes | None: this is the CSI driver's | S07, S20 |
| Load balancers | None: this is the cloud controller manager's | O25 only |
| Consolidation: empty node, cheaper replacement | Integration "Consolidation" | S08, S09, O10 |
| Drift: NodeClass change, pool altered by hand | Properties; integration "Drift" | S10, S12 |
| Drift: NodePool template change (core's own check) | Integration "NodePool template drift" | S11 |
| Expiry | Integration | S22 |
| NodePool limits | Integration | Not separately: every scenario's NodePool has a limit |
| Do-not-disrupt pods and disruption budgets (core's) | Integration "Holding disruption back" | None planned |
| `VultrNodeClass`: validation, readiness, finalizer | `pkg/controllers/nodeclass`, with a fuzz target; integration "Published manifests" | S14 |
| `VultrNodeClass` fields: `tag`, `vpcOnly`, `userData` | Unit: what is sent to the API | `tag` S10; `vpcOnly` S16; `userData` S18 |
| Deleting a node, one of several in a pool or the last; a pool still pending | State machine in `pkg/providers/instance/vke`; integration | S08, S13, O32, and every scenario's cleanup |
| A pool that never becomes active | State machine in `pkg/controllers/garbagecollection` | Cannot be produced at will |
| An active pool that VKE refuses to delete | State machine in `pkg/controllers/garbagecollection`; integration "NodeClaim lifecycle" | Cannot be produced at will |
| Garbage collection of orphaned nodes and pools | State machine | S19, O21 |
| Never touching pools the provider does not own | Properties in `vke` and `garbagecollection` | O19 |
| A lost create response; a controller restart mid-launch | State machine; integration "NodeClaim lifecycle" and "Controller restart" | O24 |
| Replacing unhealthy nodes (`nodeRepair`) | Property in `pkg/cloudprovider`; integration "Node repair" | O08, O36 |
| An instance replaced or destroyed behind Karpenter's back | Integration "NodeClaim lifecycle", on an assumption about VKE | O08, O22, O37 |
| Out-of-stock plans | Unit, with recorded responses; integration | Cannot be produced at will |
| The Vultr API client: paging, retries, rate limits, decoding | Unit and fuzz in `pkg/vultr` | O04 |
| The plan catalogue: eligibility, prices, refresh | Properties in `pkg/providers/instancetype` and `pkg/controllers/catalogue` | O04 (plans offered and available) |
| The node pool quota setting | Unit | O13 |
| A launch that Vultr refuses for a reason the provider does not know, such as a limit | Property in `pkg/cloudprovider` | O13, O14 |
| Metrics and the example alert rules | Unit and properties in `pkg/metrics` and where they are recorded; `make alerts-check` for the rules | O04, O06 |
| The chart: RBAC, two replicas, leader election, ServiceMonitor | `make chart-test` runs it on a local cluster against a fake Vultr API, without launching a node; the ServiceMonitor is only rendered | O05, O06, O26, O39 |
| The published examples, instructions and guides | Integration "Published manifests" and "Guides" | O26, O27 |
| Each Kubernetes minor | CI runs the integration suite on each | O12 |
| A cluster upgrade | None of the upgrade itself, since what VKE does is not known. Its script in `hack/tests`; its manifests in integration "The upgrade test's manifests"; nodes that VKE replaces or recycles, as far as that was seen or documented: the rows above | O16 |
| Bring-up and teardown scripts, and a node pool that never becomes active or refuses deletion | `hack/tests`, against a fake API and stand-ins for Terraform and `kubectl` | T01 to T05 |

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
