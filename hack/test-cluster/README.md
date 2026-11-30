# Test cluster

Terraform for a small VKE cluster to test the provider on, and to tear it down again.

**This spends money.** The control plane is free, but the system node and every node Karpenter launches bill by the hour until they are destroyed. With the defaults that is one `vc2-2c-4gb` node, a few cents an hour, plus whatever the test launches.

This configuration validates against the Vultr provider but has not been applied yet.

## What it creates

- A VKE cluster (`karpenter-test` in `ewr` by default).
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

`terraform output -raw cluster_id` is the value for the chart's `vultr.clusterID`. With a single system node, install the chart with `--set replicas=1`: its two replicas refuse to share a node.

## Down

Delete Karpenter's nodes first, so that their node pools are removed in an orderly way, then destroy the cluster:

```sh
kubectl delete nodepools.karpenter.sh --all
kubectl get nodeclaims.karpenter.sh     # wait until none are left
terraform destroy
```

Then check the Vultr console for anything left behind. Terraform only knows about what it created. Load balancers and block storage volumes that workloads asked for are separate Vultr resources and keep billing until deleted. Whether deleting a cluster also removes node pools Karpenter created in it has not been confirmed yet: look for stray instances after the first teardown.

## Settings

| Variable | Default | Meaning |
|---|---|---|
| `label` | `karpenter-test` | Cluster name |
| `region` | `ewr` | Vultr region id |
| `kubernetes_version` | `v1.36.6+1` | Must be one Vultr currently offers: `curl https://api.vultr.com/v2/kubernetes/versions` |
| `system_plan` | `vc2-2c-4gb` | Plan of the system pool |
| `system_nodes` | `1` | Nodes in the system pool |

Override with `-var`, for example `terraform apply -var region=ams`.

## Files that must stay out of git

`terraform.tfstate` and `kubeconfig` hold the cluster's admin credentials. Both are in this directory's `.gitignore`, along with `*.tfvars`.
