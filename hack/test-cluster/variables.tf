variable "label" {
  description = "Name of the test cluster."
  type        = string
  default     = "karpenter-test"
}

variable "region" {
  description = "Vultr region id. It must offer Kubernetes; see `GET /v2/regions`."
  type        = string
  default     = "ewr"
}

variable "kubernetes_version" {
  description = "VKE version, exactly as `GET /v2/kubernetes/versions` lists it. Vultr retires versions, so the default goes stale."
  type        = string
  default     = "v1.36.8+1"
}

variable "system_plan" {
  description = "Plan of the system node pool, where Karpenter's own pods run."
  type        = string
  default     = "vc2-2c-4gb"
}

variable "system_nodes" {
  description = "Nodes in the system pool. One is enough if the chart is installed with replicas=1."
  type        = number
  default     = 1
}

variable "kubeconfig_path" {
  description = "Where to write the kubeconfig. Defaults to ./kubeconfig; set it to keep the credential out of a synced folder."
  type        = string
  default     = null
}

variable "private_nodes" {
  description = "Give the cluster a network with a NAT Gateway, and its system nodes no public IPv4 address. The gateway bills until it is destroyed."
  type        = bool
  default     = true
}
