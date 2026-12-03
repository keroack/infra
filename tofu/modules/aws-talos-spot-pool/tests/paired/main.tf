terraform {
  required_providers {
    aws = {
      source = "hashicorp/aws"
    }
  }
}

module "network" {
  source = "../../../aws-vpc"
  target = { scope = "fixture", region = "ca-central-1", ipv4_cidr = "10.0.0.0/16" }
  subnets = {
    ca-central-1a = { ipv4_cidr = "10.0.1.0/24", ipv6_index = 1 }
  }
  prefixes = {
    kubespan_ingress = ["192.0.2.0/24", "2001:db8:1::/64"]
    kubespan_egress  = ["192.0.2.0/24", "2001:db8:1::/64"]
    dns              = ["10.0.0.2/32"]
    https            = ["0.0.0.0/0", "::/0"]
    ntp              = ["169.254.169.123/32"]
  }
}

locals {
  pool  = { scope = "fixture", region = "ca-central-1", role = "worker", require_ca_qc = true }
  image = { owner_id = "123456789012", region = "ca-central-1", platform = "aws", version = "v1.14.6", profile = "stateless-spot" }
  scheduling = {
    cluster_id = "fixture-dev"
    labels     = { "keroack.xyz/capacity" = "spot" }
    taints     = { "keroack.xyz/capacity" = "spot:NoSchedule" }
  }
  worker = <<-EOT
    version: v1alpha1
    machine:
      type: worker
      nodeLabels:
        keroack.xyz/capacity: spot
      nodeTaints:
        keroack.xyz/capacity: spot:NoSchedule
  EOT
}

module "amd64" {
  source                = "../.."
  network               = module.network.network
  pool                  = merge(local.pool, { name = "fixed-amd", architecture = "amd64" })
  image                 = merge(local.image, { id = "ami-00000000000000011", architecture = "amd64", schematic = "1111111111111111111111111111111111111111111111111111111111111111" })
  instance_types        = ["t3a.medium", "c7a.large"]
  capacity              = { min = 1, max = 3, desired = 2 }
  scheduling            = local.scheduling
  machine_configuration = local.worker
}

module "arm64" {
  source                = "../.."
  network               = module.network.network
  pool                  = merge(local.pool, { name = "burst-arm", architecture = "arm64" })
  image                 = merge(local.image, { id = "ami-00000000000000012", architecture = "arm64", schematic = "2222222222222222222222222222222222222222222222222222222222222222" })
  instance_types        = ["t4g.medium", "c7g.medium"]
  capacity              = { min = 0, max = 3, autoscale = true }
  scheduling            = local.scheduling
  machine_configuration = local.worker
}

output "pools" {
  value = { amd64 = module.amd64.pool, arm64 = module.arm64.pool }
}

output "security_groups" {
  value = module.network.network.security_groups
}
