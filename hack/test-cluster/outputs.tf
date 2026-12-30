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

output "outbound_address" {
  description = "The address from which private nodes call out, for the API key's access control list. Empty without private_nodes."
  value       = join(" ", flatten(vultr_nat_gateway.nodes[*].public_ips))
}

output "nat_gateway_monthly" {
  description = "What Vultr says the NAT Gateway costs in a month, in dollars. Empty without private_nodes."
  value       = join(" ", vultr_nat_gateway.nodes[*].billing_monthly)
}
