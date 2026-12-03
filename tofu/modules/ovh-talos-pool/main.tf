variable "pool" {
  description = "The BHS5 AMD64 fixed pool, carrying its name, scope, role and admitted Longhorn, gateway or serving flags."
  type        = any
  nullable    = false

  validation {
    condition     = try(var.pool.region == "BHS5" && var.pool.architecture == "amd64", false)
    error_message = "OVH requires an admitted AMD64 placement in BHS5. ARM64 awaits regional flavor qualification."
  }
}

variable "target" {
  description = "Admitted BHS5 flavor, Nova and Cinder availability zone, Neutron network and subnets, and optional Cinder volume type."
  type = object({
    flavor_id         = string
    availability_zone = string
    network_id        = string
    subnet_ids        = set(string)
    volume_type       = optional(string)
  })
  nullable = false

  validation {
    condition = try(
      length(var.target.subnet_ids) > 0 &&
      alltrue([for id in concat([var.target.network_id], tolist(var.target.subnet_ids)) : can(regex("^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$", id))]) &&
      alltrue([for name in [var.target.flavor_id, var.target.availability_zone] : can(regex("^[a-zA-Z0-9][a-zA-Z0-9_.-]*$", name))]), false
    )
    error_message = "Pass the admitted flavor ID, availability zone, Neutron network UUID and subnet UUIDs."
  }
}

variable "images" {
  description = "Glance catalog of staged raw artifacts keyed by lowercase SHA-256, with Talos version, schematic, architecture, platform, profile and local path."
  type = map(object({
    version      = string
    schematic    = string
    architecture = string
    platform     = string
    profile      = string
    path         = string
  }))
  nullable = false

  validation {
    condition = alltrue([for checksum, image in var.images : try(
      image.architecture == "amd64" && can(regex("^[0-9a-f]{64}$", checksum)) &&
      endswith(image.path, ".raw") && filesha256(image.path) == checksum, false
    )])
    error_message = "Each staged OpenStack AMD64 .raw artifact must match its catalog SHA-256."
  }
}

variable "selected_image" {
  description = "SHA-256 catalog key for new nodes. Each existing node requires its birth key to stay in the catalog."
  type        = string
  nullable    = false
}

variable "nodes" {
  description = "Fixed hostnames and each Longhorn node's own named Cinder disk and integer size."
  type        = any
  nullable    = false
}

variable "machine_configurations" {
  description = "Sensitive raw Talos MachineConfigs by hostname for the Nova config drive."
  type        = map(string)
  sensitive   = true
  nullable    = false
}

variable "prefixes" {
  description = "Peer CIDRs by flow. Supply kubespan_ingress, kubespan_egress, dns, ntp and https, plus gateway_ingress or tunnel when selected."
  type        = map(set(string))
  nullable    = false
}

locals {
  flows = concat(
    ["kubespan_ingress", "kubespan_egress", "dns", "ntp", "https"],
    try(tobool(var.pool.gateway) == true, false) ? ["gateway_ingress"] : [],
    try(tobool(var.pool.serving) == true, false) ? ["tunnel"] : [],
  )
  name = "${var.pool.scope}-${var.pool.name}"
  rules = {
    for rule in flatten([
      for rule in values(module.contract.rules) : [
        for cidr in rule.cidrs : merge(rule, { cidr = cidr })
      ]
    ]) : "${rule.ingress}/${rule.protocol}/${rule.port}/${rule.cidr}" => rule
  }
}

module "contract" {
  source = "../talos-vps-pool-inputs"

  pool                   = var.pool
  nodes                  = var.nodes
  machine_configurations = var.machine_configurations
  platform               = "openstack"
  images                 = var.images
  selected_image         = var.selected_image
  flows                  = local.flows
  prefixes               = var.prefixes
}

data "openstack_compute_flavor_v2" "pool" {
  region    = var.pool.region
  flavor_id = var.target.flavor_id
}

resource "openstack_images_image_v2" "talos" {
  for_each = var.images

  region           = var.pool.region
  name             = "${local.name}-talos-${each.value.version}-${each.key}"
  local_file_path  = each.value.path
  disk_format      = "raw"
  container_format = "bare"
  visibility       = "private"
  verify_checksum  = true
  properties = {
    architecture    = "x86_64"
    talos_version   = each.value.version
    talos_schematic = each.value.schematic
    talos_profile   = each.value.profile
    artifact_sha256 = each.key
  }
}

resource "openstack_networking_secgroup_v2" "pool" {
  region               = var.pool.region
  name                 = local.name
  delete_default_rules = true
  stateful             = true
}

resource "openstack_networking_secgroup_rule_v2" "pool" {
  for_each = local.rules

  region            = var.pool.region
  security_group_id = openstack_networking_secgroup_v2.pool.id
  direction         = each.value.ingress ? "ingress" : "egress"
  ethertype         = strcontains(each.value.cidr, ":") ? "IPv6" : "IPv4"
  protocol          = each.value.protocol
  port_range_min    = each.value.port
  port_range_max    = each.value.port
  remote_ip_prefix  = each.value.cidr
}

resource "openstack_networking_port_v2" "node" {
  for_each = module.contract.node_names

  region                = var.pool.region
  name                  = each.key
  network_id            = var.target.network_id
  port_security_enabled = true
  security_group_ids    = [openstack_networking_secgroup_v2.pool.id]

  dynamic "fixed_ip" {
    for_each = var.target.subnet_ids
    content {
      subnet_id = fixed_ip.value
    }
  }

  depends_on = [openstack_networking_secgroup_rule_v2.pool]
}

resource "terraform_data" "birth_image" {
  for_each = module.contract.node_names
  input    = module.contract.selected_image

  lifecycle {
    ignore_changes = [input]
  }
}

resource "openstack_compute_instance_v2" "node" {
  for_each = module.contract.node_names

  name              = each.key
  region            = var.pool.region
  availability_zone = var.target.availability_zone
  flavor_id         = data.openstack_compute_flavor_v2.pool.id
  image_id          = try(openstack_images_image_v2.talos[terraform_data.birth_image[each.key].input].id, null)
  config_drive      = true
  user_data         = module.contract.machine_configurations[each.key]

  network {
    port = openstack_networking_port_v2.node[each.key].id
  }

  lifecycle {
    ignore_changes       = [image_id, user_data]
    replace_triggered_by = [terraform_data.birth_image[each.key]]

    precondition {
      condition     = contains(keys(var.images), terraform_data.birth_image[each.key].input)
      error_message = "Keep the Glance birth image registered until all nodes that use it are retired."
    }
    precondition {
      condition     = data.openstack_compute_flavor_v2.pool.id == var.target.flavor_id
      error_message = "The BHS5 flavor lookup must return the admitted flavor ID."
    }
  }
}

resource "openstack_blockstorage_volume_v3" "data" {
  for_each = module.contract.disks

  name              = each.key
  region            = var.pool.region
  availability_zone = var.target.availability_zone
  volume_type       = var.target.volume_type
  size              = each.value.size_gib
}

resource "openstack_compute_volume_attach_v2" "data" {
  for_each = { for name, disk in module.contract.disks : disk.node => name }

  region      = var.pool.region
  instance_id = openstack_compute_instance_v2.node[each.key].id
  volume_id   = openstack_blockstorage_volume_v3.data[each.value].id
}

output "nodes" {
  description = "Nova instance, guarded Neutron port, underlay IPs and dedicated Cinder volume identities by hostname."
  value = {
    for name, instance in openstack_compute_instance_v2.node : name => {
      id           = instance.id
      port_id      = openstack_networking_port_v2.node[name].id
      underlay_ips = openstack_networking_port_v2.node[name].all_fixed_ips
      data_disk_id = try(openstack_compute_volume_attach_v2.data[name].volume_id, null)
    }
  }
}
