variable "network" {
  description = "The ready network output of aws-vpc in the admitted scope and region."
  type        = any
  nullable    = false
}

variable "pool" {
  description = "Named fixed pool with scope, region, architecture, role and optional require_ca_qc, gateway, serving and longhorn flags."
  type        = any
  nullable    = false

  validation {
    condition = try(
      contains(["controlplane", "worker"], var.pool.role) &&
      (!try(tobool(var.pool.longhorn) == true, false) || (var.pool.role == "worker" && !try(tobool(var.pool.gateway) == true, false))), false
    )
    error_message = "Use a controlplane or worker role. Only a worker pool without a gateway can select the Longhorn profile."
  }
}

variable "image" {
  description = "Pinned AWS AMI id, owner_id, region, platform, architecture, Talos version, schematic and profile."
  type        = any
  nullable    = false
}

variable "instance_type" {
  description = "Admitted EC2 instance type for the fixed pool."
  type        = string
  nullable    = false

  validation {
    condition     = can(regex("^[a-z0-9-]+[.][a-z0-9]+$", var.instance_type))
    error_message = "Pass an exact EC2 instance type."
  }
}

variable "nodes" {
  description = "Fixed hostnames mapped to regional subnet zones. Every Longhorn node requires a dedicated EBS disk name and size."
  type = map(object({
    zone      = string
    data_disk = optional(object({ name = string, size_gib = number }))
  }))
  nullable = false

  validation {
    condition = try(
      length(var.nodes) > 0 &&
      alltrue([for name, node in var.nodes :
        can(regex("^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$", name)) &&
        startswith(node.zone, var.pool.region) && can(regex("^[a-z]$", trimprefix(node.zone, var.pool.region))) &&
        (node.data_disk != null) == try(tobool(var.pool.longhorn) == true, false) &&
        (node.data_disk == null ? true : (
          can(regex("^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$", node.data_disk.name)) &&
          node.data_disk.size_gib > 0 && node.data_disk.size_gib == floor(node.data_disk.size_gib)
        ))
      ]) &&
      length(distinct([for node in values(var.nodes) : node.data_disk.name if node.data_disk != null])) ==
      length([for node in values(var.nodes) : node.data_disk if node.data_disk != null]), false
    )
    error_message = "Pass a valid hostname and regional zone for every node. Each Longhorn node must have its own named disk with a positive integer size. Other nodes must omit the disk."
  }
}

variable "machine_configurations" {
  description = "Sensitive raw Talos MachineConfigs keyed by stable hostname. An existing node keeps its birth configuration."
  type        = map(string)
  sensitive   = true
  nullable    = false

  validation {
    condition = (
      toset(keys(var.machine_configurations)) == toset(keys(var.nodes)) &&
      alltrue([for config in values(var.machine_configurations) : try(
        can(regex("^version: v1alpha1[ \t]*\r?\n", trimspace(config))) &&
        yamldecode(split("\n---\n", trimspace(replace(config, "\r\n", "\n")))[0]).machine.type == var.pool.role &&
        floor(length(base64encode(config)) * 3 / 4) - length(regexall("=", base64encode(config))) <= 16384, false
      )])
    )
    error_message = "Pass exactly one raw Talos MachineConfig of at most 16 KiB and matching the fixed pool role for each node."
  }
}

module "boot" {
  source = "../aws-talos-pool-inputs"

  network        = var.network
  pool           = var.pool
  image          = var.image
  instance_types = [var.instance_type]
}

resource "terraform_data" "birth" {
  for_each = var.nodes
  input    = var.pool.architecture

  lifecycle {
    ignore_changes = [input]
  }
}

resource "aws_instance" "node" {
  for_each               = var.nodes
  region                 = var.pool.region
  subnet_id              = lookup(module.boot.selection.subnet_ids, each.value.zone, null)
  vpc_security_group_ids = module.boot.selection.security_groups
  instance_type          = var.instance_type
  ami                    = module.boot.selection.ami_id
  user_data              = var.machine_configurations[each.key]

  metadata_options {
    http_endpoint               = "enabled"
    http_tokens                 = "required"
    http_put_response_hop_limit = 1
  }

  root_block_device {
    delete_on_termination = true
    encrypted             = true
    volume_type           = "gp3"
  }

  tags = { Name = each.key, TalosScope = var.pool.scope, TalosPool = var.pool.name }

  lifecycle {
    # Existing nodes take Talos upgrades through the authenticated in-place lifecycle.
    ignore_changes       = [ami, user_data]
    replace_triggered_by = [terraform_data.birth[each.key]]

    precondition {
      condition     = terraform_data.birth[each.key].input == var.pool.architecture
      error_message = "A fixed node keeps its birth architecture. Explicitly replace its terraform_data.birth instance for an approved architecture transition."
    }
    precondition {
      condition     = module.boot.selection.valid_placement && contains(keys(module.boot.selection.subnet_ids), each.value.zone)
      error_message = "The node must use a guarded subnet within its admitted scope, AWS region and jurisdiction."
    }
    precondition {
      condition     = module.boot.selection.valid_ami && module.boot.selection.valid_instance_types
      error_message = "AMI ID, owner, EBS root and architecture must match the pinned artifact and instance type."
    }
  }
}

resource "aws_ebs_volume" "data" {
  for_each = { for node in values(var.nodes) : node.data_disk.name => node if node.data_disk != null }

  region            = var.pool.region
  availability_zone = each.value.zone
  size              = each.value.data_disk.size_gib
  type              = "gp3"
  encrypted         = true
  tags              = { Name = each.key, TalosScope = var.pool.scope, TalosPool = var.pool.name }

  lifecycle {
    precondition {
      condition     = module.boot.selection.valid_placement && contains(keys(module.boot.selection.subnet_ids), each.value.zone)
      error_message = "The dedicated disk must use a zone within the node's admitted scope, AWS region and jurisdiction."
    }
  }
}

resource "aws_volume_attachment" "data" {
  for_each = { for name, node in var.nodes : name => node.data_disk.name if node.data_disk != null }

  region      = var.pool.region
  device_name = "/dev/sdf"
  instance_id = aws_instance.node[each.key].id
  volume_id   = aws_ebs_volume.data[each.value].id
}

output "nodes" {
  description = "Instance, underlay and dedicated disk identities by stable hostname. API endpoints stay private to the cluster."
  value = { for name, instance in aws_instance.node : name => {
    id             = instance.id
    private_ipv4   = instance.private_ip
    public_ipv4    = instance.public_ip
    ipv6_addresses = instance.ipv6_addresses
    data_disk_id   = try(aws_volume_attachment.data[name].volume_id, null)
  } }
}
