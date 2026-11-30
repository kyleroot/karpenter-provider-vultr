output "cluster_id" {
  description = "The VKE cluster id: the chart's vultr.clusterID."
  value       = vultr_kubernetes.test.id
}

output "region" {
  value = vultr_kubernetes.test.region
}

output "endpoint" {
  value = vultr_kubernetes.test.endpoint
}

output "kubeconfig_path" {
  description = "Use as KUBECONFIG."
  value       = local_sensitive_file.kubeconfig.filename
}
