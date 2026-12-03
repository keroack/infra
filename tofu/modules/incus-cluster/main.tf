# A cluster's infrastructure on its machine's Incus: its network, a forward on each address that
# publishes its ports, a VM for each node and the block volumes the VMs attach. A consumer names
# every one; the module holds nothing it is not given.

terraform {
  required_providers {
    incus = {
      source  = "lxc/incus"
      version = "~> 1.2"
    }
  }
}

variable "remote" {
  description = "The Incus remote of the cluster's machine, or none for the provider's default."
  type        = string
  default     = null
}

variable "network" {
  description = "The cluster's network: its name, its type, Incus's bridge unless named, and its configuration."
  type = object({
    name   = string
    type   = optional(string, "bridge")
    config = optional(map(string), {})
  })
  default = null
}

variable "forwards" {
  description = "The network's forwards, by listen address: each one's description and ports."
  type = map(object({
    description = optional(string, "")
    ports = list(object({
      description    = optional(string, "")
      protocol       = string
      listen_port    = string
      target_address = string
      target_port    = string
    }))
  }))
  default = {}
}

variable "volumes" {
  description = "The block volumes the VMs attach, by name: each one's pool and configuration."
  type = map(object({
    pool   = string
    config = optional(map(string), {})
  }))
  default = {}
}

variable "instances" {
  description = "The cluster's VMs, by name: each one's image, configuration and devices."
  type = map(object({
    image  = string
    config = optional(map(string), {})
    devices = optional(map(object({
      type       = string
      properties = map(string)
    })), {})
  }))
  default = {}
}

resource "incus_network" "cluster" {
  count  = var.network == null ? 0 : 1
  remote = var.remote
  name   = var.network.name
  type   = var.network.type
  config = var.network.config
}

resource "incus_network_forward" "published" {
  for_each       = var.forwards
  remote         = var.remote
  network        = incus_network.cluster[0].name
  listen_address = each.key
  description    = each.value.description
  ports          = each.value.ports
}

resource "incus_storage_volume" "disk" {
  for_each     = var.volumes
  remote       = var.remote
  pool         = each.value.pool
  name         = each.key
  content_type = "block"
  config       = each.value.config
}

resource "incus_instance" "node" {
  for_each = var.instances
  remote   = var.remote
  name     = each.key
  type     = "virtual-machine"
  image    = each.value.image
  config   = each.value.config

  dynamic "device" {
    for_each = each.value.devices
    content {
      name       = device.key
      type       = device.value.type
      properties = device.value.properties
    }
  }

  depends_on = [incus_network.cluster, incus_storage_volume.disk]

  lifecycle {
    # A VM keeps the image it first booted, which an upgrade in place moves past, and what a
    # kubeadm bootstrap records on a control plane as it runs: its init, and the configuration
    # that init read.
    ignore_changes = [image, config["user.keroack.kubeadm-init"], config["user.keroack.kubeadm-config"]]
  }
}
