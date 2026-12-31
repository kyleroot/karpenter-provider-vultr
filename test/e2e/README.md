# Live end-to-end tests

These run against a real VKE cluster with the chart installed in it. They check what the unit and integration tests cannot: that a node really joins, that pods really move, and that Vultr's side ends up clean.

**They spend money**, a dollar or two for the full suite, on whichever Vultr account the API key belongs to.

**Status: the whole suite last ran on 2026-12-31**, three times (VKE v1.36.8, Karpenter 1.16, the chart installed by `up.sh`). In `ord` 21 of 22 scenarios passed twice: the first time all but `scheduling-vpc-only`, for a fault in the provider that is fixed since, and the second time all but `drift-pool-altered`, whose node took 13 minutes to join. In `ewr` 20 of 22 passed: `consolidation-replace-node` and `scheduling-taints-tolerations` got in each other's way, and have been changed since. A run in which all of them pass is still wanted. Details are in [the plan](PLAN.md#scenarios) and on [the design page](../../docs/design.md#milestones).

**[The live test plan](PLAN.md)** lists everything to be checked on a real cluster: these scenarios with their last results, the observations made by hand, and the order of a run.

The tests are written for [Chainsaw](https://kyverno.github.io/chainsaw/): each scenario is a folder holding a `chainsaw-test.yaml` and the manifests it applies and asserts on.

## Scenarios

| Test | Category | Smoke | What it verifies |
|---|---|---|---|
| `baseline-scale-up-down` | baseline | yes | A pending pod gets a node with the expected labels; removing the pod removes the node and its place in the VKE node pool |
| `scheduling-node-selector` | scheduling | | A pod that selects a plan family gets that family, though a cheaper one is allowed |
| `scheduling-taints-tolerations` | scheduling | | The NodePool's taint is on the node; a tolerating pod runs, another stays pending and launches nothing |
| `scheduling-instance-size` | scheduling | | A 3-CPU pod gets a 4-vCPU plan |
| `scheduling-ephemeral-storage` | scheduling | | A storage request that fits runs; one no plan can hold launches nothing |
| `scheduling-vke-labels` | scheduling | | A pod that selects on the labels VKE sets itself gets a node, and the node carries them with the values the provider declares |
| `scheduling-vpc-only` | scheduling | | A `vpcOnly` VultrNodeClass launches a node that joins, runs a pod and has no public IPv4 address; records the labels VKE gives it |
| `scheduling-capacity-type-warning` | scheduling | | A NodePool that requires `capacity-type In [spot]` emits an `OnDemandNotAllowed` warning |
| `storage-block-volume` | storage | | A pod with a Vultr block storage volume runs on a Karpenter node |
| `consolidation-empty-node` | consolidation | | Two pods on two nodes of one node pool; when one pod goes, its node goes and the other stays |
| `consolidation-replace-node` | consolidation | | When a workload shrinks, its node is replaced by a cheaper plan |
| `drift-nodeclass` | drift | | Changing the VultrNodeClass replaces the node, and the new node's pool has the new setting |
| `drift-nodepool-template` | drift | | Changing a NodePool template label replaces the node |
| `drift-pool-altered` | drift | | Altering a Karpenter-managed VKE node pool out of band triggers `NodePoolAltered` drift and replaces the node |
| `lifecycle-rapid-delete-pending` | lifecycle | | Deleting a NodePool while its node is still pending eventually deletes both the NodeClaim and the node |
| `lifecycle-nodeclass-finalizer` | lifecycle | | Deleting a VultrNodeClass waits until its NodeClaims are gone |
| `lifecycle-node-reboot` | lifecycle | | Rebooting a node's instance does not leave Karpenter's unregistered taint on it; the node keeps its NodeClaim and its pod runs again |
| `nodeclass-user-data` | nodeclass | | Cloud-init given in `userData` has run on the node: a pod reads a file it wrote |
| `lifecycle-orphan-pool` | lifecycle | | A node pool with Karpenter's labels and no NodeClaim is deleted by garbage collection |
| `storage-volume-survives-replacement` | storage | | A block storage volume follows its pod to the replacement node, with its data |
| `scheduling-tight-fit` | scheduling | | A pod that leaves little room on its plan runs on the first node launched for it |
| `lifecycle-expiry` | lifecycle | | A node older than `expireAfter` is replaced, and is gone from Vultr too |
| `gpu-scale-up-down` | gpu | | Only through `hack/e2e/gpu.sh`: a pod that asks for a GPU gets a GPU node and sees the GPU, an ordinary pod does not, and the node goes with the pod |
| `overlay-price` | overlay | | Only through `hack/e2e/overlay.sh`: a NodeOverlay that makes a dearer plan the cheaper one changes the plan launched, and the node stays; a NodePool it does not name gets the other plan |
| `overlay-resource` | overlay | | Only through `hack/e2e/overlay.sh`: a pod that asks for a resource no plan has launches nothing until a NodeOverlay adds it; the node then offers it through a device plugin, and the pod runs |

Selectors, for `make e2e E2E_SELECTOR=...`:

| Selector | Runs |
|---|---|
| `all=true` | Everything (the default) |
| `smoke=true` | The baseline test only: the quickest check that the provider works at all |
| `versions=true` | The scenarios whose outcome could depend on the Kubernetes version, for a cluster on another minor than the full run's |
| `category=baseline`, `scheduling`, `storage`, `consolidation`, `drift`, `lifecycle`, `nodeclass` | One category |

## Running

You need `terraform`, `kubectl`, Go, GNU `timeout` (coreutils), and a Vultr API key. The key's access control list must allow the addresses the calls come from: your machine's, and the cluster's nodes, since the controller runs there. In practice that means allowing any address, so use a key for an account kept for testing.

```sh
export VULTR_API_KEY=...
hack/e2e/up.sh                 # creates the cluster and installs the chart; prints two exports
export KUBECONFIG=... VKE_CLUSTER_ID=...
make e2e                       # or: make e2e E2E_SELECTOR=smoke=true
hack/e2e/down.sh               # destroys everything, then checks the account
```

`up.sh` runs the image of the checked-out commit, tagged `sha-` and its first seven characters, or the tag in `E2E_IMAGE_TAG`. The `image` workflow publishes it for every push to `main`; for a commit that is only on a branch, start the workflow on that branch by hand. If the image cannot be pulled, `up.sh` stops before it creates anything (`hack/e2e/image-exists.py`).

The image is public, so pulling it needs no login. If `GHCR_TOKEN` and `GHCR_USERNAME` are set, `up.sh` makes a pull secret of them; there is no need to set them.

Set `E2E_REGION` to make the cluster in another region than `ewr`.

The cluster's system node has no public IPv4 address. It calls out through a NAT Gateway, whose one address is what the API key's access control list has to admit: `up.sh` prints it before it installs the chart. The gateway bills by itself until `down.sh` has run. Karpenter's nodes have public addresses unless their VultrNodeClass says `vpcOnly: true`, as in `scheduling-vpc-only`. `E2E_PRIVATE_NODES=false` makes a cluster without the gateway, as before; `scheduling-vpc-only` cannot pass there. First used on 2026-12-31.

### GPU and other plans

`make e2e` never launches a GPU node. On a cluster made by `up.sh`, `hack/e2e/gpu.sh` runs the one scenario that does, up to a cost you give it, and removes the node whatever happens. (Written 2026-12-25, and tried only against stand-ins.)

```sh
E2E_GPU_MAX_COST=1 hack/e2e/gpu.sh
```

`hack/e2e/survey.py` lists the plans that could be VKE nodes, whether they are in stock in a region, and what launching each once would cost. It creates nothing and needs no API key.

`hack/e2e/survey.sh` launches one plan of each family and size, on a cluster of its own, and reports where the provider's prediction was wrong. **It spends money**, up to a ceiling you give it; `E2E_SURVEY_DRY_RUN=1` prints the plans and the cost instead. It destroys the cluster whatever happens. Run B in [the plan](PLAN.md#b-one-plan-of-each-family-and-size) has the details. (Written 2026-12-25, and tried only against stand-ins.)

### A cluster upgrade

`hack/e2e/upgrade.py` starts an upgrade of the test cluster's Kubernetes version and records what happens to its nodes, with the manifests in `upgrade/`. It is not a Chainsaw scenario, because an upgrade cannot be undone or repeated on the same cluster. **It spends money**, since VKE replaces nodes. Follow run E in [the plan](PLAN.md#e-a-cluster-upgrade). (Written 2026-12-30, and tried only against stand-ins.)

### NodeOverlays

`make e2e` runs with the feature gates as they are by default, so it leaves out the two overlay scenarios. On a cluster made by `up.sh`, and after the suite, `hack/e2e/overlay.sh` checks the stock and the prices of their two plans, turns `settings.featureGates.nodeOverlay` on, runs them, removes their nodes and turns the gate off again, whatever happens. First run on VKE on 2026-12-31: both passed, in nine minutes.

### What the run did on Vultr's side

The controller counts its requests to the Vultr API, how long launches wait for a node, and how often it has to remove a taint VKE put back (see [Monitoring](../../docs/monitoring.md)). `hack/e2e/metrics.py` saves those metrics and reports what changed over a run:

```sh
kubectl -n karpenter port-forward deploy/karpenter 8080:8080 &   # not needed when the controller runs on your machine
hack/e2e/metrics.py save ~/.local/state/karpenter-e2e/before.prom
make e2e
hack/e2e/metrics.py save ~/.local/state/karpenter-e2e/after.prom
hack/e2e/metrics.py report ~/.local/state/karpenter-e2e/after.prom --since ~/.local/state/karpenter-e2e/before.prom
```

Keep the report with the run's results. With `--strict` it exits with an error if any request to the Vultr API ended in a server error or without a response.

### What the nodes were like

Each scenario deletes its nodes when it ends. `hack/e2e/record.py` looks at the cluster every 15 seconds while the suite runs, and afterwards reports every NodeClaim with its plan and times, which nodes were slow to register, how Karpenter's estimate of allocatable resources compares with the node's own figure, and which of VKE's pods landed on Karpenter's nodes:

```sh
hack/e2e/record.py watch ~/.local/state/karpenter-e2e/run.jsonl &
make e2e
kill %1
hack/e2e/record.py report ~/.local/state/karpenter-e2e/run.jsonl
```

### Bringing up and tearing down

`up.sh` keeps Terraform state and the kubeconfig in `~/.local/state/karpenter-e2e`, outside the repository.

`up.sh` creates the cluster on the newest patch of VKE v1.36, the minor last tested live, as Vultr lists it at that moment. Set `E2E_KUBERNETES` to another minor (`v1.37`) or to a full version to change that. `make e2e` writes its JUnit report to `reports/`, which git ignores.

**Always run `down.sh`**, even after a failure. It deletes the Deployments, volume claims and load balancers in the `default` namespace and Karpenter's NodePools, waits up to fifteen minutes for the nodes and five more for the volumes and load balancers, destroys the cluster, and then deletes any cluster in the account whose name starts with the test cluster's label, and after it any network so named, with its NAT Gateway. If it reports that something is left, read what it says: it names what is left and whether it may still be billing.

Every wait in both scripts has a limit, in seconds, that an environment variable changes. The Vultr API calls and `kubectl` requests in between have timeouts of their own.

| Script | Waits for | Variable | Default | Why |
|---|---|---|---|---|
| `up.sh` | `terraform apply` | `E2E_APPLY_LIMIT` | 1800 | The Vultr provider alone would wait an hour. How long a cluster takes has not been recorded, so this is a guess on the generous side. |
| `up.sh` | the system node pool to be `active` and list its node | `E2E_POOL_LIMIT` | 900 | Twice the slowest node seen (7m16s on 2026-11-30) |
| `up.sh` | a node to register, and then to be Ready | `E2E_NODE_LIMIT` (for each) | 900 | The same |
| `down.sh` | Karpenter's nodes to go | `E2E_DRAIN_LIMIT` | 900 | A pool cannot be deleted before it is active, so the same again |
| `down.sh` | volumes and load balancers to go | `E2E_VOLUME_LIMIT` | 300 | A guess: how long they take has not been recorded |
| `down.sh` | `terraform destroy` | `E2E_DESTROY_LIMIT` | 600 | It makes one delete call and does not wait for the cluster to go |
| `down.sh` | the last clean-up of the account | `E2E_CLEANUP_LIMIT` | 600 | A last chance for a pending pool to become active |

When bring-up fails, or a node pool does not become active in time, `up.sh` stops, lists the cluster and its node pools as Vultr reports them, and exits with an error. It deletes nothing: run `down.sh` next. (Written 2026-12-24, and tried only against stand-ins for Terraform, `kubectl` and the API.)

When teardown cannot finish (changed after the run of 2026-12-22, and since tried only against stand-ins for the Vultr API and `kubectl`):

- NodeClaims that have not gone after the wait are listed, with Karpenter's node pools on VKE and their status. A pool that is not `active` is the one in the way.
- Volumes and load balancers that have not gone are listed. They are Vultr resources of their own; `hack/cleanup-account.py --everything` shows whether they are still in the account.
- If `terraform destroy` fails, the kubeconfig is put back, so the cluster can still be reached.
- A cluster that VKE refuses to delete has its active node pools deleted, so that their nodes stop billing. What remains is an empty cluster and the pool that never became active, which only Vultr support can remove.
- The script exits with an error and says what is left: each cluster, its node pools with their status and nodes, and Vultr's last answer to deleting them. It then lists the account's other instances, load balancers, volumes, NAT Gateways and VPCs, which it does not touch.

The network that VKE makes for a cluster, named `VKE-Network-` and the cluster's id, stayed behind after `terraform destroy` on 2026-12-26. `down.sh` removes it once the cluster is gone, and no other. (Tried only against a stand-in for the API.)

In GitHub Actions the `e2e` workflow does the same. It starts only by hand, and needs the `VULTR_API_KEY` repository secret.

## Writing a test

1. **One folder per scenario**, named `<category>-<what>`, with its manifests beside its `chainsaw-test.yaml`. `common/` is only for what several scenarios share.
2. **Labels:** every test has `all: "true"` and exactly one `category`; the GPU and overlay tests have no `all`, so that they run only when asked for. Add `versions: "true"` to a test whose outcome could depend on the Kubernetes version. Add `smoke: "true"` only to a test that belongs in the quick run.
3. **Each test creates its own NodePool**, named `e2e-<something>`, and its workloads select it with `karpenter.sh/nodepool`. That is what lets tests run side by side. The shared VultrNodeClass `e2e` is created by `up.sh`; a test that changes a NodeClass makes its own.
4. **Every test NodePool carries the taint** `e2e.karpenter.ksroot.com/test=true:NoSchedule` and a CPU limit. The taint keeps stray pods off test nodes; the limit caps what a broken test can spend. (The GPU NodePool has the taint `nvidia.com/gpu` instead, which NVIDIA's DaemonSets tolerate.)
   **And it leaves out plans with 1 vCPU** (`karpenter.ksroot.com/instance-cpu` greater than 1), and has no `weight`. VKE's own `calico-typha` pods land on test nodes and tolerate every taint. When one has no room, or is alone on a node that a cheaper plan could replace, Karpenter makes a node for it in the first NodePool that fits, which can be another test's: on 2026-12-31 a `vc2-1c-2gb` node appeared that way in the NodePool of `scheduling-taints-tolerations`, which counts its nodes. So `make e2e` first applies `common/nodepool.yaml`, a NodePool for such pods. Its weight puts it before all others, and no test's pod can use it, since each selects its own NodePool. It is removed at the end, and `make e2e` then waits up to fifteen minutes for its nodes to go. The GPU and overlay scenarios run without it. (Added after that run; tried with Karpenter's scheduler against the fake Vultr API, not yet on VKE.)
5. **Check Vultr's side** as well as the cluster's where it matters, with `hack/e2e/pools.py`.
6. **Leave cleanup to Chainsaw**, which deletes what a test applied; anything a test creates with a script, it deletes itself.
7. **Update the table above** when adding a test, and give it a row in [the plan](PLAN.md).
8. **A question whose answer is not known yet** is recorded by a step that prints what it finds and does not judge it, with a row for the observation in the plan.

Waits are long (see `.chainsaw.yaml`) because a VKE node takes about three minutes to join, and now and then up to 13 (2026-12-30 and 2026-12-31), and a node pool cannot be deleted until it is active.
