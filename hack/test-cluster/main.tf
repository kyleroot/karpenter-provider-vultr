# A small VKE cluster for testing the Karpenter provider.
#
# The control plane is free. The system pool below bills by the hour, as do
# the NAT Gateway and every node Karpenter launches during a test.

# A network of the cluster's own, with a way out for nodes that have no public
# address. hack/cleanup-account.py knows it by its description, which has to
# be the cluster's label.
resource "vultr_vpc" "nodes" {
  count       = var.private_nodes ? 1 : 0
  region      = var.region
  description = var.label
}

resource "vultr_nat_gateway" "nodes" {
  count  = var.private_nodes ? 1 : 0
  vpc_id = vultr_vpc.nodes[0].id
  label  = var.label
}

resource "vultr_kubernetes" "test" {
  label   = var.label
  region  = var.region
  version = var.kubernetes_version
  vpc_id  = one(vultr_vpc.nodes[*].id)

  # VKE refuses a VPC-only node pool while the network has no NAT Gateway
  # (seen 2026-12-30). This also has the gateway outlive the cluster when
  # both are destroyed.
  depends_on = [vultr_nat_gateway.nodes]

  # The one pool Karpenter does not manage. Its nodes carry no
  # karpenter.sh/nodepool label, which is what keeps Karpenter's pods on it.
  node_pools {
    label         = "system"
    plan          = var.system_plan
    node_quantity = var.system_nodes
    auto_scaler   = false
    vpc_only      = var.private_nodes
  }
}

# The cluster's admin kubeconfig, for kubectl and helm. It is a credential:
# the file is created readable only by you, and is ignored by git. It also
# ends up in the Terraform state, which is ignored by git too.
data "vultr_kubernetes_kubeconfig" "test" {
  cluster_id = vultr_kubernetes.test.id
}

resource "local_sensitive_file" "kubeconfig" {
  # The API returns the kubeconfig base64-encoded; fall back to the raw value
  # in case the provider ever decodes it itself.
  content = try(
    base64decode(data.vultr_kubernetes_kubeconfig.test.kube_config),
    data.vultr_kubernetes_kubeconfig.test.kube_config,
  )
  filename        = coalesce(var.kubeconfig_path, "${path.module}/kubeconfig")
  file_permission = "0600"
}
