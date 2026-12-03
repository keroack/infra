terraform {
  required_providers {
    aws = {
      source = "hashicorp/aws"
    }
  }
}

variable "network" {
  description = "The associated aws-vpc network output."
  type = object({
    scope   = string
    region  = string
    vpc_id  = string
    subnets = map(object({ id = string }))
    security_groups = object({
      transport = string
      gateway   = optional(string)
      serving   = optional(string)
    })
  })
  nullable = false
}

variable "pool" {
  description = "Admitted pool placement, role and optional network and storage roles."
  type = object({
    name          = string
    scope         = string
    region        = string
    architecture  = string
    role          = string
    require_ca_qc = optional(bool, false)
    gateway       = optional(bool, false)
    serving       = optional(bool, false)
    longhorn      = optional(bool, false)
  })
  nullable = false

  validation {
    condition = try(
      can(regex("^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$", var.pool.name)) &&
      can(regex("^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$", var.pool.scope)) &&
      can(regex("^[a-z]{2}(-[a-z]+)+-[0-9]+$", var.pool.region)) &&
      contains(["amd64", "arm64"], var.pool.architecture), false
    )
    error_message = "The pool requires a valid name, an explicit AWS scope and region, and an amd64 or arm64 architecture."
  }
}

variable "image" {
  description = "The pinned regional AWS AMI and Talos artifact identity."
  type = object({
    id           = string
    owner_id     = string
    region       = string
    platform     = string
    architecture = string
    version      = string
    schematic    = string
    profile      = string
  })
  nullable = false
}

variable "instance_types" {
  description = "Exact EC2 types selected by the caller, in order for mixed pools."
  type        = list(string)
  nullable    = false
}

locals {
  architecture = lookup({ amd64 = "x86_64", arm64 = "arm64" }, var.pool.architecture, null)
  profile = (var.pool.longhorn ? "stateful-longhorn" :
    (var.pool.role == "controlplane" || var.pool.gateway) ? "cp-gateway" :
  "stateless-spot")
}

data "aws_ami" "talos" {
  region      = var.pool.region
  owners      = [var.image.owner_id]
  most_recent = false
  filter {
    name   = "image-id"
    values = [var.image.id]
  }

  lifecycle {
    precondition {
      condition = try(
        var.image.region == var.pool.region && var.image.platform == "aws" &&
        var.image.architecture == var.pool.architecture && local.architecture != null &&
        var.image.profile == local.profile &&
        can(regex("^ami-[0-9a-f]{17}$", var.image.id)) &&
        can(regex("^[0-9]{12}$", var.image.owner_id)) &&
        can(regex("^v1\\.[0-9]+\\.[0-9]+([-+][0-9A-Za-z.-]+)?$", var.image.version)) &&
        can(regex("^[0-9a-f]{64}$", var.image.schematic)), false
      )
      error_message = "Pass the immutable AMI ID, owner, Talos version and schematic for the pool's AWS platform, region, architecture and profile."
    }
  }
}

data "aws_ec2_instance_type" "selected" {
  for_each      = toset(var.instance_types)
  region        = var.pool.region
  instance_type = each.key
}

output "selection" {
  description = "Provider-bound boot image, network placement and instance type checks for the public AWS modules."
  value = {
    subnet_ids = { for zone, subnet in var.network.subnets : zone => subnet.id }
    security_groups = compact([
      var.network.security_groups.transport,
      var.pool.gateway ? var.network.security_groups.gateway : null,
      var.pool.serving ? var.network.security_groups.serving : null,
    ])
    ami_id           = data.aws_ami.talos.id
    root_device_name = data.aws_ami.talos.root_device_name
    valid_placement = try(
      var.pool.scope == var.network.scope && var.pool.region == var.network.region &&
      (!var.pool.require_ca_qc || var.pool.region == "ca-central-1") &&
      can(regex("^vpc-[0-9a-f]{17}$", var.network.vpc_id)) &&
      length(var.network.subnets) > 0 &&
      alltrue([for zone, subnet in var.network.subnets :
        startswith(zone, var.pool.region) && can(regex("^[a-z]$", trimprefix(zone, var.pool.region))) &&
        can(regex("^subnet-[0-9a-f]{17}$", subnet.id))
      ]) &&
      alltrue([for group in [
        var.network.security_groups.transport,
        var.pool.gateway ? var.network.security_groups.gateway : var.network.security_groups.transport,
        var.pool.serving ? var.network.security_groups.serving : var.network.security_groups.transport,
      ] : can(regex("^sg-[0-9a-f]{17}$", group))]), false
    )
    valid_ami = try(
      data.aws_ami.talos.id == var.image.id && data.aws_ami.talos.owner_id == var.image.owner_id &&
      data.aws_ami.talos.architecture == local.architecture && data.aws_ami.talos.root_device_type == "ebs" &&
      startswith(data.aws_ami.talos.root_device_name, "/dev/"), false
    )
    valid_instance_types = alltrue([for instance_type in values(data.aws_ec2_instance_type.selected) :
      try(contains(instance_type.supported_architectures, local.architecture), false)
    ])
    same_scheduling_shape = length(distinct([for instance_type in values(data.aws_ec2_instance_type.selected) : jsonencode({
      cpu                    = instance_type.default_vcpus
      memory_mib             = instance_type.memory_size
      gpus                   = instance_type.gpus
      fpgas                  = instance_type.fpgas
      inference_accelerators = instance_type.inference_accelerators
      neuron_devices         = instance_type.neuron_devices
      media_accelerators     = instance_type.media_accelerators
    })])) == 1
  }
}
