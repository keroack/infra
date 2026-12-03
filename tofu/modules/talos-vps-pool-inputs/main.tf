variable "pool" {
  description = "Fixed pool identity, placement, Talos role and admitted optional capabilities."
  type = object({
    name          = string
    scope         = string
    region        = string
    architecture  = string
    role          = string
    longhorn      = optional(bool, false)
    gateway       = optional(bool, false)
    serving       = optional(bool, false)
    require_ca_qc = optional(bool, false)
  })
  nullable = false

  validation {
    condition = try(
      alltrue([for name in [var.pool.name, var.pool.scope] : can(regex("^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$", name))]) &&
      trimspace(var.pool.region) != "" && contains(["amd64", "arm64"], var.pool.architecture) &&
      contains(["controlplane", "worker"], var.pool.role) &&
      (!var.pool.longhorn || (var.pool.role == "worker" && !var.pool.gateway)), false
    )
    error_message = "Declare a named fixed pool and scope, region, architecture and role. Longhorn requires a worker pool without a gateway."
  }
}

variable "nodes" {
  description = "Stable node names with a uniquely named whole block disk on every Longhorn node."
  type        = map(object({ data_disk = optional(object({ name = string, size_gib = number })) }))
  nullable    = false

  validation {
    condition = try(
      length(var.nodes) > 0 &&
      alltrue([for name, node in var.nodes :
        can(regex("^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$", name)) &&
        (node.data_disk != null) == var.pool.longhorn &&
        (node.data_disk == null ? true : (
          can(regex("^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$", node.data_disk.name)) &&
          node.data_disk.size_gib > 0 && node.data_disk.size_gib == floor(node.data_disk.size_gib)
        ))
      ]) &&
      length(distinct([for node in var.nodes : node.data_disk.name if node.data_disk != null])) ==
      length([for node in var.nodes : node.data_disk if node.data_disk != null]), false
    )
    error_message = "Use valid hostnames and one distinct named disk with a positive integer size for every Longhorn node. Other nodes omit dedicated disks."
  }
}

variable "machine_configurations" {
  description = "Sensitive Talos MachineConfigs keyed by exactly the stable node names."
  type        = map(string)
  sensitive   = true
  nullable    = false

  validation {
    condition = (
      toset(keys(var.machine_configurations)) == toset(keys(var.nodes)) &&
      alltrue([for config in values(var.machine_configurations) : try(
        can(regex("^version: v1alpha1[ \t]*\r?\n", trimspace(config))) &&
        yamldecode(split("\n---\n", trimspace(replace(config, "\r\n", "\n")))[0]).machine.type == var.pool.role, false
      )])
    )
    error_message = "Pass one raw Talos MachineConfig for each node, matching the pool role."
  }
}

variable "platform" {
  description = "The native Talos image platform selected by the enclosing module."
  type        = string
}

variable "images" {
  description = "Catalog of pinned Talos artifact provenance."
  type = map(object({
    version      = string
    schematic    = string
    architecture = string
    platform     = string
    profile      = string
  }))
  nullable = false

  validation {
    condition = try(alltrue([for image in values(var.images) :
      image.platform == var.platform && contains(["amd64", "arm64"], image.architecture) &&
      can(regex("^v1\\.[0-9]+\\.[0-9]+([-+][0-9A-Za-z.-]+)?$", image.version)) &&
      can(regex("^[0-9a-f]{64}$", image.schematic)) &&
      contains(["cp-gateway", "stateful-longhorn", "stateless-spot"], image.profile)
    ]), false)
    error_message = "Pin each artifact's Talos release, schematic, platform, architecture and profile."
  }
}

variable "selected_image" {
  description = "Selected image catalog key for new machines."
  type        = string
  nullable    = false

  validation {
    condition = try(
      var.images[var.selected_image].architecture == var.pool.architecture &&
      var.images[var.selected_image].profile == local.profile, false
    )
    error_message = "Select a catalog image matching the pool architecture and role profile."
  }
}

variable "flows" {
  description = "Underlay flow names supported and selected by the enclosing module."
  type        = set(string)
}

variable "prefixes" {
  description = "Explicit IPv4 and IPv6 CIDRs for each selected underlay flow."
  type        = map(set(string))
  nullable    = false

  validation {
    condition = try(toset(keys(var.prefixes)) == var.flows && alltrue([
      for cidrs in values(var.prefixes) : length(cidrs) > 0 && alltrue([for cidr in cidrs : can(cidrhost(cidr, 0))])
    ]), false)
    error_message = "Supply explicit nonempty CIDR sets for exactly the selected underlay flows."
  }
}

locals {
  profile = var.pool.longhorn ? "stateful-longhorn" : (var.pool.gateway || var.pool.role == "controlplane" ? "cp-gateway" : "stateless-spot")
  flows = {
    kubespan_ingress = { ingress = true, port = 51820, protocols = ["udp"] }
    gateway_ingress  = { ingress = true, port = 41641, protocols = ["udp"] }
    kubespan_egress  = { ingress = false, port = 51820, protocols = ["udp"] }
    dns              = { ingress = false, port = 53, protocols = ["tcp", "udp"] }
    ntp              = { ingress = false, port = 123, protocols = ["udp"] }
    https            = { ingress = false, port = 443, protocols = ["tcp"] }
    tunnel           = { ingress = false, port = 7844, protocols = ["tcp", "udp"] }
  }
}

output "node_names" {
  value = toset(keys(var.nodes))
}

output "disks" {
  value = {
    for name, node in var.nodes : node.data_disk.name => { node = name, size_gib = node.data_disk.size_gib }
    if node.data_disk != null
  }
}

output "machine_configurations" {
  value     = var.machine_configurations
  sensitive = true
}

output "selected_image" {
  value = var.selected_image
}

output "rules" {
  value = {
    for rule in flatten([
      for name in var.flows : [
        for protocol in local.flows[name].protocols : {
          ingress  = local.flows[name].ingress
          port     = local.flows[name].port
          protocol = protocol
          cidrs    = var.prefixes[name]
        }
      ]
    ]) : "${rule.ingress}/${rule.protocol}/${rule.port}" => rule
  }
}
