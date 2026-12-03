variable "network" {
  description = "The ready network output of aws-vpc in the admitted scope and region."
  type        = any
  nullable    = false
}

variable "pool" {
  description = "Named Spot worker pool with scope, region, architecture and optional require_ca_qc and serving flags."
  type        = any
  nullable    = false

  validation {
    condition = try(
      var.pool.role == "worker" && !try(tobool(var.pool.longhorn) == true, false) && !try(tobool(var.pool.gateway) == true, false), false
    )
    error_message = "Spot pools accept only stateless workers without a gateway or Longhorn disks."
  }
}

variable "image" {
  description = "Pinned stateless AWS AMI id, owner_id, region, platform, architecture, Talos version, schematic and profile."
  type        = any
  nullable    = false
}

variable "instance_types" {
  description = "Distinct EC2 overrides, in preference order and of the same architecture as the AMI. The first type models scale-from-zero."
  type        = list(string)
  nullable    = false

  validation {
    condition = (
      length(var.instance_types) > 0 && length(distinct(var.instance_types)) == length(var.instance_types) &&
      alltrue([for instance_type in var.instance_types : can(regex("^[a-z0-9-]+[.][a-z0-9]+$", instance_type))])
    )
    error_message = "Pass a nonempty ordered list of distinct EC2 instance types."
  }
}

variable "capacity" {
  description = "Integer ASG min and max. Use desired for a fixed ASG or autoscale for controller-owned desired capacity."
  type = object({
    min       = number
    max       = number
    desired   = optional(number)
    autoscale = optional(bool, false)
  })
  nullable = false

  validation {
    condition = try(
      var.capacity.min >= 0 && var.capacity.max >= max(1, var.capacity.min) &&
      alltrue([for size in [var.capacity.min, var.capacity.max] : size == floor(size)]) &&
      (var.capacity.autoscale ? var.capacity.desired == null :
        (var.capacity.desired >= var.capacity.min && var.capacity.desired <= var.capacity.max &&
      var.capacity.desired == floor(var.capacity.desired))), false
    )
    error_message = "Set nonnegative integer capacity bounds with positive max. Set desired within bounds only for a fixed ASG."
  }
}

variable "scheduling" {
  description = "Cluster ID and Talos worker labels and taints. Taint values have the format value:Effect."
  type = object({
    cluster_id = string
    labels     = map(string)
    taints     = map(string)
  })
  nullable = false

  validation {
    condition = try(
      can(regex("^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$", var.scheduling.cluster_id)) &&
      var.scheduling.cluster_id != "enabled" &&
      var.scheduling.labels["keroack.xyz/capacity"] == "spot" &&
      var.scheduling.taints["keroack.xyz/capacity"] == "spot:NoSchedule" &&
      alltrue([for value in values(var.scheduling.taints) : can(regex("^[^:]*:(NoSchedule|PreferNoSchedule|NoExecute)$", value))]), false
    )
    error_message = "Set the cluster ID, keroack.xyz/capacity=spot label and keroack.xyz/capacity=spot:NoSchedule taint."
  }
}

variable "machine_configuration" {
  description = "Sensitive raw Talos worker MachineConfig shared by every instance. Preserve automatic per-instance hostnames."
  type        = string
  sensitive   = true
  nullable    = false

  validation {
    condition = try(
      can(regex("^version: v1alpha1[ \t]*\r?\n", trimspace(var.machine_configuration))) &&
      floor(length(base64encode(var.machine_configuration)) * 3 / 4) - length(regexall("=", base64encode(var.machine_configuration))) <= 16384, false
    )
    error_message = "Pass a raw Talos MachineConfig of at most 16 KiB."
  }
}

locals {
  machine_documents = try([
    for document in split("\n---\n", trimspace(replace(var.machine_configuration, "\r\n", "\n"))) :
    yamldecode(document)
  ], [])
  machine = try(local.machine_documents[0].machine, null)
  kube_node_documents = [
    for document in local.machine_documents : document
    if try(document.kind, "") == "KubeNodeConfig"
  ]
  kube_node           = length(local.kube_node_documents) == 1 ? local.kube_node_documents[0] : null
  has_legacy_labels   = try(local.machine.nodeLabels != null, false)
  has_legacy_taints   = try(local.machine.nodeTaints != null, false)
  has_kubenode_labels = try(local.kube_node.labels != null, false)
  has_kubenode_taints = try(local.kube_node.taints != null, false)
  effective_labels = (
    local.has_kubenode_labels ? try(tomap(local.kube_node.labels), null) :
    local.has_legacy_labels ? try(tomap(local.machine.nodeLabels), null) : null
  )
  effective_taints = (
    local.has_kubenode_taints ? try(tomap(local.kube_node.taints), null) :
    local.has_legacy_taints ? try(tomap(local.machine.nodeTaints), null) : null
  )
  user_data      = base64encode(var.machine_configuration)
  autoscaler_tag = "k8s.io/cluster-autoscaler"
  discovery_tags = var.capacity.autoscale ? merge(
    {
      "${local.autoscaler_tag}/enabled"                      = "true"
      "${local.autoscaler_tag}/${var.scheduling.cluster_id}" = "owned"
    },
    { for key, value in var.scheduling.labels : "${local.autoscaler_tag}/node-template/label/${key}" => value },
    { for key, value in var.scheduling.taints : "${local.autoscaler_tag}/node-template/taint/${key}" => value },
  ) : {}
}

module "boot" {
  source = "../aws-talos-pool-inputs"

  network        = var.network
  pool           = var.pool
  image          = var.image
  instance_types = var.instance_types
}

resource "aws_launch_template" "pool" {
  region                 = var.pool.region
  name                   = "${var.scheduling.cluster_id}-${var.pool.name}"
  image_id               = module.boot.selection.ami_id
  instance_type          = var.instance_types[0]
  vpc_security_group_ids = module.boot.selection.security_groups
  user_data              = local.user_data

  metadata_options {
    http_endpoint               = "enabled"
    http_tokens                 = "required"
    http_put_response_hop_limit = 1
  }

  block_device_mappings {
    device_name = module.boot.selection.root_device_name
    ebs {
      encrypted             = true
      volume_type           = "gp3"
      delete_on_termination = "true"
    }
  }

  lifecycle {
    precondition {
      condition     = module.boot.selection.valid_placement
      error_message = "The Spot pool must use guarded subnets within its admitted scope, AWS region and jurisdiction."
    }
    precondition {
      condition     = module.boot.selection.valid_ami && module.boot.selection.valid_instance_types
      error_message = "AMI ID, owner, EBS root and architecture must match the pinned artifact and every override."
    }
    precondition {
      condition = try(
        local.machine.type == "worker" &&
        length(local.kube_node_documents) <= 1 &&
        !(local.has_legacy_labels && local.has_kubenode_labels) &&
        !(local.has_legacy_taints && local.has_kubenode_taints) &&
        local.effective_labels == var.scheduling.labels &&
        local.effective_taints == var.scheduling.taints, false
      )
      error_message = "The Talos worker MachineConfig labels and taints (in KubeNodeConfig or legacy machine.nodeLabels/nodeTaints) must unambiguously and exactly match the declared scheduling labels and taints."
    }
    precondition {
      condition = (
        try(local.machine.network.hostname == null || local.machine.network.hostname == "", true) &&
        alltrue([for document in local.machine_documents : try(document.kind, "") != "HostnameConfig" || (
          try(document.hostname == null || document.hostname == "", true) && try(document.auto != "off", true)
        )])
      )
      error_message = "The shared Spot MachineConfig must preserve automatic per-instance hostnames."
    }
    precondition {
      condition     = !var.capacity.autoscale || module.boot.selection.same_scheduling_shape
      error_message = "An autoscaled pool requires the same CPU, memory and accelerator shape in every override."
    }
  }
}

resource "aws_autoscaling_group" "pool" {
  region              = var.pool.region
  name                = aws_launch_template.pool.name
  min_size            = var.capacity.min
  max_size            = var.capacity.max
  desired_capacity    = var.capacity.desired
  vpc_zone_identifier = values(module.boot.selection.subnet_ids)
  capacity_rebalance  = true

  mixed_instances_policy {
    instances_distribution {
      on_demand_base_capacity                  = 0
      on_demand_percentage_above_base_capacity = 0
      spot_allocation_strategy                 = "price-capacity-optimized"
    }

    launch_template {
      launch_template_specification {
        launch_template_id = aws_launch_template.pool.id
        version            = tostring(aws_launch_template.pool.latest_version)
      }

      dynamic "override" {
        for_each = var.instance_types
        content {
          instance_type = override.value
        }
      }
    }
  }

  dynamic "tag" {
    for_each = local.discovery_tags
    content {
      key                 = tag.key
      value               = tag.value
      propagate_at_launch = false
    }
  }

  lifecycle {
    precondition {
      condition = length(local.discovery_tags) <= 50 && alltrue([
        for key, value in local.discovery_tags : length(key) <= 128 && length(value) <= 256
      ])
      error_message = "Discovery tags must fit the AWS ASG tag count, key and value limits."
    }
  }
}

output "pool" {
  description = "Regional ASG identity and exact launch template version for the scoped controller handoff."
  value = {
    name                   = var.pool.name
    region                 = var.pool.region
    autoscaling_group_name = aws_autoscaling_group.pool.name
    autoscaling_group_arn  = aws_autoscaling_group.pool.arn
    template_version       = aws_launch_template.pool.latest_version
  }
}
