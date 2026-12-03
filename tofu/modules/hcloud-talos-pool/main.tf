variable "pool" {
  description = "Named Hetzner project and fixed pool placement, architecture, role and optional Longhorn or serving flags."
  type        = any
  nullable    = false

  validation {
    condition = try(
      contains(["ash", "hil", "fsn1", "nbg1", "hel1"], var.pool.region) &&
      !try(tobool(var.pool.require_ca_qc) == true, false) && !try(tobool(var.pool.gateway) == true, false), false
    )
    error_message = "Select an admitted Hetzner location for a pool without a CA-QC requirement or gateway listener."
  }
}

variable "server_type" {
  description = "The admitted Hetzner server type in the selected location."
  type        = string
  nullable    = false

  validation {
    condition     = can(regex("^[a-z][a-z0-9-]+$", var.server_type))
    error_message = "Pass the exact Hetzner server type name."
  }
}

variable "image" {
  description = "Preuploaded project snapshot ID with its pinned Talos release, full schematic, platform, architecture and profile."
  type = object({
    snapshot_id  = number
    version      = string
    schematic    = string
    architecture = string
    platform     = string
    profile      = string
  })
  nullable = false

  validation {
    condition     = try(var.image.snapshot_id > 0 && var.image.snapshot_id == floor(var.image.snapshot_id), false)
    error_message = "Pass an exact numeric Hetzner snapshot ID."
  }
}

variable "nodes" {
  description = "Fixed hostnames and each Longhorn node's own named volume and integer size."
  type        = any
  nullable    = false
}

variable "machine_configurations" {
  description = "Sensitive raw Talos MachineConfigs by hostname for Hetzner metadata."
  type        = map(string)
  sensitive   = true
  nullable    = false
}

variable "prefixes" {
  description = "Peer CIDRs by flow. Supply kubespan_ingress, kubespan_egress, dns, ntp and https, plus tunnel when selected."
  type        = map(set(string))
  nullable    = false
}

locals {
  architecture = lookup({ amd64 = "x86", arm64 = "arm" }, var.pool.architecture, null)
  image_labels = {
    os             = "talos"
    version        = var.image.version
    "schematic-hi" = substr(var.image.schematic, 0, 32)
    "schematic-lo" = substr(var.image.schematic, 32, 32)
    arch           = var.image.architecture
  }
  pool_labels = { talos-scope = var.pool.scope, talos-pool = var.pool.name }
}

module "contract" {
  source = "../talos-vps-pool-inputs"

  pool                   = var.pool
  nodes                  = var.nodes
  machine_configurations = var.machine_configurations
  platform               = "hcloud"
  images                 = { (tostring(var.image.snapshot_id)) = var.image }
  selected_image         = tostring(var.image.snapshot_id)
  flows = concat(
    ["kubespan_ingress", "kubespan_egress", "dns", "ntp", "https"],
    try(tobool(var.pool.serving) == true, false) ? ["tunnel"] : [],
  )
  prefixes = var.prefixes
}

data "hcloud_images" "talos" {
  with_selector     = join(",", [for name, value in local.image_labels : "${name}=${value}"])
  with_architecture = [local.architecture]
  with_status       = ["available"]
  most_recent       = false

  lifecycle {
    postcondition {
      condition = try(
        length(self.images) == 1 && self.images[0].id == tonumber(module.contract.selected_image) &&
        self.images[0].type == "snapshot" && self.images[0].architecture == local.architecture &&
        alltrue([for name, value in local.image_labels : self.images[0].labels[name] == value]), false
      )
      error_message = "The unique available Hetzner snapshot must match the pinned ID, architecture and all Talos image labels."
    }
  }
}

data "hcloud_server_type" "pool" {
  name = var.server_type
}

resource "hcloud_firewall" "pool" {
  name   = var.pool.name
  labels = local.pool_labels

  dynamic "rule" {
    for_each = module.contract.rules
    content {
      direction       = rule.value.ingress ? "in" : "out"
      protocol        = rule.value.protocol
      port            = tostring(rule.value.port)
      source_ips      = rule.value.ingress ? rule.value.cidrs : null
      destination_ips = rule.value.ingress ? null : rule.value.cidrs
    }
  }
}

resource "terraform_data" "birth" {
  for_each = module.contract.node_names
  input    = var.pool.architecture

  lifecycle {
    ignore_changes = [input]
  }
}

resource "hcloud_server" "node" {
  for_each = module.contract.node_names

  name         = each.key
  location     = var.pool.region
  server_type  = var.server_type
  image        = try(tostring(data.hcloud_images.talos.images[0].id), null)
  user_data    = module.contract.machine_configurations[each.key]
  firewall_ids = [tonumber(hcloud_firewall.pool.id)]
  labels       = local.pool_labels

  lifecycle {
    ignore_changes       = [image, user_data]
    replace_triggered_by = [terraform_data.birth[each.key]]

    precondition {
      condition     = terraform_data.birth[each.key].input == var.pool.architecture
      error_message = "A fixed server keeps its birth architecture. Explicitly replace its terraform_data.birth instance for an approved transition."
    }
    precondition {
      condition = data.hcloud_server_type.pool.architecture == local.architecture && anytrue([
        for location in data.hcloud_server_type.pool.locations : location.name == var.pool.region && location.available == true
      ])
      error_message = "The Hetzner server type must match the pinned architecture and be available at the admitted location."
    }
  }
}

resource "hcloud_volume" "data" {
  for_each = module.contract.disks

  name     = each.key
  location = var.pool.region
  size     = each.value.size_gib
  labels   = local.pool_labels
}

resource "hcloud_volume_attachment" "data" {
  for_each = { for name, disk in module.contract.disks : disk.node => name }

  volume_id = tonumber(hcloud_volume.data[each.value].id)
  server_id = tonumber(hcloud_server.node[each.key].id)
  automount = false
}

output "nodes" {
  description = "Server identity, provider-assigned underlay IP addresses and dedicated volume ID by hostname."
  value = {
    for name, server in hcloud_server.node : name => {
      id           = tonumber(server.id)
      ipv4         = server.ipv4_address
      ipv6         = server.ipv6_address
      data_disk_id = try(hcloud_volume_attachment.data[name].volume_id, null)
    }
  }
}
