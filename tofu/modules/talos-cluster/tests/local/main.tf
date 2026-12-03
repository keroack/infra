terraform {
  required_providers {
    talos = {
      source = "siderolabs/talos"
    }
    incus = {
      source = "lxc/incus"
    }
  }
}

variable "running" {
  type = bool
}

variable "commissioned" {
  type = bool
}

locals {
  address = "192.0.2.10"
}

module "cluster" {
  source = "../.."
  cluster = {
    name               = "synthetic-local"
    endpoint           = "https://${local.address}:6443"
    discovery_endpoint = "https://192.0.2.2:3000"
    talos_version      = "v1.14.6"
    kubernetes_version = "1.37.2"
    pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
    service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
  }
  nodes = { cp-one = { role = "controlplane" } }
  bootstrap = {
    node         = "cp-one"
    address      = local.address
    commissioned = var.commissioned
    ready        = one(terraform_data.authenticated[*].output)
  }
}

module "pool" {
  source    = "../../../incus-talos-pool"
  providers = { incus = incus }
  target    = { remote = "fixture-daemon", project = "fixture-cluster", profile = "fixture-profile", bridge = "fixture-bridge", pool = "fixture-pool" }
  running   = var.running
  nodes = {
    cp-one = {
      image = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
      mac   = "02:00:00:00:00:10", cpus = 2, memory_mib = 2816, root_gib = 10
    }
  }
  machine_configurations = module.cluster.machine_configurations
}

# Stand-in for the caller's authenticated Talos observation, produced after VM creation.
resource "terraform_data" "authenticated" {
  count = var.commissioned ? 1 : 0
  input = { node = module.pool.node_names["cp-one"], address = local.address }
}

output "node" {
  value = module.pool.node_names["cp-one"]
}

output "kubeconfig" {
  value     = module.cluster.kubeconfig
  sensitive = true
}
