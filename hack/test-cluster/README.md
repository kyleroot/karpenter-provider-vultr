# Test cluster

Terraform for a small VKE cluster to test the provider on, and to tear it down again.

**This spends money.** The control plane is free, but the system node and every node Karpenter launches bill by the hour until they are destroyed. With the defaults that is one `vc2-2c-4gb` node, a few cents an hour, and a NAT Gateway, plus whatever the test launches. The gateway is $0.03 an hour, or about $21.90 for a month of 730 hours (the price the maintainer gave on 2026-12-31; it was not on the pages of Vultr's documentation read the day before). Once it is there, `terraform output nat_gateway_monthly` says what Vultr charges: $20 a month on 2026-12-31.

This configuration was applied and destroyed on 2026-11-30; destroying the cluster also removed its instances and its VPC. It was applied again on 2026-12-22 for the live suite. That time one Karpenter pool was stuck `pending`, and the API refuses to delete a cluster in that state, so `terraform destroy` could not finish (see [Operations](../../docs/operations.md#cleaning-up-by-hand)). A failed destroy also removes the local `kubeconfig` file, because Terraform deletes it before the cluster; `terraform apply` writes it again, and `hack/e2e/down.sh` keeps a copy. On 2026-12-30 it was applied in `ord` and destroyed again with nothing left behind. On 2026-12-31 the same was done with the NAT Gateway, and `terraform destroy` ended with an error: the gateway cannot be removed while the cluster's instances are still going. `hack/e2e/down.sh` goes on by itself and removes it; after a `terraform destroy` by hand, run it again a minute later.

## What it creates

- A VKE cluster (`karpenter-test` in `ewr` by default).
- A network (VPC) with a NAT Gateway, both named after the cluster. The nodes of the system pool have no public IPv4 address and call out through the gateway. First used on 2026-12-31, in `ord`. `-var private_nodes=false` leaves both out.
- One node pool, `system`, for Karpenter's own pods. Karpenter does not manage it.
- A `kubeconfig` file in this directory, readable only by you.

## Up

```sh
export VULTR_API_KEY=...        # never put the key in a file here
cd hack/test-cluster
terraform init
terraform apply

export KUBECONFIG="$(terraform output -raw kubeconfig_path)"
kubectl get nodes
```

`terraform output -raw outbound_address` is the address to admit in the API key's access control list. `terraform output -raw cluster_id` is the value for the chart's `vultr.clusterID`. With a single system node, install the chart with `--set replicas=1`: its two replicas refuse to share a node.

## Down

Delete Karpenter's nodes first, so that their node pools are removed in an orderly way, then destroy the cluster:

```sh
kubectl delete nodepools.karpenter.sh --all
kubectl get nodeclaims.karpenter.sh     # wait until none are left
terraform destroy
```

Then check the Vultr console for anything left behind. Terraform only knows about what it created. Load balancers and block storage volumes that workloads asked for are separate Vultr resources and keep billing until deleted. Deleting a cluster while Karpenter-created pools still exist has only been tried with a pool that was `pending`, which the API refuses: look for stray instances if you skip the first step.

## If something is left behind

`hack/cleanup-account.py` lists what tests left in the account, and deletes it when asked:

```sh
export VULTR_API_KEY=...
hack/cleanup-account.py            # list test clusters (label starting "karpenter-test")
hack/cleanup-account.py --delete   # delete them, with their node pools, load balancers and volumes, then their networks
```

A cluster that holds a node pool which is not yet `active` cannot be deleted: VKE answers 409. `--delete` then deletes that cluster's active node pools one at a time, the system pool included, so that their nodes stop billing, names the pool in the way, and keeps trying for ten minutes (`--wait`). Then it says what is left, with Vultr's last answer about it, and lists what else the account holds. If the pool never becomes active, the cluster stays, empty, until Vultr support removes it. After the run of 2026-12-22 this was done by hand, and the stuck pool's instance was deleted as well; the account then listed no instances, and the control plane itself is free.

For an account used only for testing, `--everything` also covers every instance, load balancer, volume, NAT Gateway and VPC. It refuses to run unless `VULTR_TEST_ACCOUNT_EMAIL` matches the account the key belongs to, so that it cannot empty the wrong account.

The listing has been run against a real account. The delete was run once, on 2026-12-22, against a cluster holding a pending pool, and was refused. Deleting a blocked cluster's active pools was added after that and has been tried only against a fake API (`make test-scripts`).

## Settings

| Variable | Default | Meaning |
|---|---|---|
| `label` | `karpenter-test` | Cluster name |
| `region` | `ewr` | Vultr region id |
| `kubernetes_version` | `v1.36.8+1` | Must be one Vultr currently offers. Vultr retires versions every few weeks, so the default goes stale: pass `-var kubernetes_version=$(../vke-version.py v1.36)` for the newest patch of a minor |
| `system_plan` | `vc2-2c-4gb` | Plan of the system pool |
| `system_nodes` | `1` | Nodes in the system pool |
| `private_nodes` | `true` | A network with a NAT Gateway, and system nodes without a public IPv4 address |
| `kubeconfig_path` | `./kubeconfig` | Where the kubeconfig is written |

Override with `-var`, for example `terraform apply -var region=ams`.

## Files that must stay out of git

`terraform.tfstate` and `kubeconfig` hold the cluster's admin credentials. Both are in this directory's `.gitignore`, along with `*.tfvars`.

If this checkout is in a synced folder, keep them elsewhere:

```sh
S=~/.local/state/karpenter-test && mkdir -p "$S"
terraform apply -state="$S/terraform.tfstate" -var kubeconfig_path="$S/kubeconfig"
terraform destroy -state="$S/terraform.tfstate" -var kubeconfig_path="$S/kubeconfig"
```
