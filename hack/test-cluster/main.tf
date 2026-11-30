# A small VKE cluster for testing the Karpenter provider.
#
# The control plane is free. The system pool below bills by the hour, as does
# every node Karpenter launches during a test.
resource "vultr_kubernetes" "test" {
  label   = var.label
  region  = var.region
  version = var.kubernetes_version

  # The one pool Karpenter does not manage. Its nodes carry no
  # karpenter.sh/nodepool label, which is what keeps Karpenter's pods on it.
  node_pools {
    label         = "system"
    plan          = var.system_plan
    node_quantity = var.system_nodes
    auto_scaler   = false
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
