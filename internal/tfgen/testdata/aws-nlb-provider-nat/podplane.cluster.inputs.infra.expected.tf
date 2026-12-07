# Cluster infrastructure inputs. Changes may add, replace, or remove provider resources.

variable "vpc_id" {
  description = "Existing VPC ID; changing it replaces network placement."
  type = string
  default = ""
}

variable "vpc_cidr_ipv4" {
  description = "Managed VPC IPv4 CIDR; changing it may replace networking."
  type = string
  default = "172.18.0.0/16"
}

variable "ip_mode" {
  description = "IP stack: ipv4-only, dual-stack, or ipv6-only. Changing it requires destroying and recreating the cluster."
  type = string
  default = "dual-stack"

  validation {
    condition = contains(["ipv4-only", "dual-stack", "ipv6-only"], var.ip_mode)
    error_message = "ip_mode must be ipv4-only, dual-stack, or ipv6-only."
  }
}

locals {
  ipv4_enabled = var.ip_mode != "ipv6-only"
  ipv6_enabled = var.ip_mode != "ipv4-only"
}

variable "enable_ssm" {
  description = "SSM access; changing it updates AWS infrastructure and VM bootstrap."
  type = bool
  default = true
}

variable "nat_mode" {
  description = "Choose provider-managed NAT or Nstance-managed NAT. Changing modes requires destroying and recreating the cluster."
  type = string
  default = "provider"
}

variable "fixed_public_ipv4_count" {
  description = "Number of static public IPv4 addresses to reserve for each NAT subnet when using Nstance-managed NAT."
  type = number
  default = 0
}

locals {
  subnets = {
    "control-plane" = {
      "us-east-1a" = [{ ipv4_cidr = "172.18.1.0/24", ipv6_netnum = 2, nat_subnet = "public" }]
    }
    "ingress" = {
      "us-east-1a" = [{ ipv4_cidr = "172.18.2.0/24", ipv6_netnum = 3, nat_subnet = "public" }]
    }
    "nstance" = {
      "us-east-1a" = [{ ipv4_cidr = "172.18.20.0/28", ipv6_netnum = 1, nat_subnet = "public" }]
    }
    "public" = {
      "us-east-1a" = [{ ipv4_cidr = "172.18.10.0/28", ipv6_netnum = 0, public = true, nat_gateway = true }]
    }
  }
  load_balancers = {
    "api" = { listeners = [{ port = 6443, target_port = 6443, proxy_port = 6443 }], subnets = "public", public = true }
    "main" = { listeners = [{ port = 443, target_port = 443, proxy_port = 443 }], subnets = "public", public = true }
  }
}

# Cluster identity and placement. Changing these values is not supported in place;
# destroy the cluster, then update podplane.cluster.jsonc and recreate it.
locals {
  cluster_id = "test-cluster"
  spiffe_trust_domain = "k8s.example.com"
  name_prefix = "test-cluster"
  provider_kind = "aws"
  provider_account = "123456789012"
  provider_region = "us-east-1"
}
