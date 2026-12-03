variable "pool" {
  description = "Named estate-operated Contabo scope and admitted AMD64 worker pool placement."
  type        = any
  nullable    = false

  validation {
    condition = try(
      contains(["EU", "US-central", "US-east", "US-west", "SIN"], var.pool.region) &&
      var.pool.architecture == "amd64" && var.pool.role == "worker" &&
      alltrue([for flag in ["require_ca_qc", "longhorn", "gateway"] : !try(tobool(var.pool[flag]) == true, false)]), false
    )
    error_message = "Contabo supports admitted AMD64 workers with no CA-QC requirement, dedicated disk or gateway."
  }
}

variable "target" {
  description = "Admitted Contabo account identity, product, estate-operator scope, non-PII declaration and configuration path."
  type = object({
    account_id    = string
    account_scope = string
    product_id    = string
    non_pii       = bool
    delivery_mode = optional(string, "nocloud")
  })
  nullable = false

  validation {
    condition = try(
      var.target.account_scope == "estate-operator" && var.target.non_pii &&
      can(regex("^[a-zA-Z0-9][a-zA-Z0-9_.-]*$", var.target.account_id)) && can(regex("^[^[:space:]]+$", var.target.product_id)) &&
      contains(["nocloud", "private-maintenance"], var.target.delivery_mode), false
    )
    error_message = "Pass an admitted account and product ID, estate-operator scope, non-PII workloads and a supported delivery mode."
  }
}

variable "images" {
  description = "Contabo image catalog keyed by staged QCOW2 SHA-256. Use a verified HTTPS object named <sha256>.qcow2."
  type = map(object({
    version      = string
    schematic    = string
    architecture = string
    platform     = string
    profile      = string
    url          = string
  }))
  sensitive = true
  nullable  = false

  validation {
    condition = alltrue([for checksum, image in var.images : try(
      image.architecture == "amd64" && can(regex("^[0-9a-f]{64}$", checksum)) &&
      can(regex("^https://[^/@?#[:space:]]+/[^#[:space:]]+$", image.url)) &&
      basename(split("?", image.url)[0]) == "${checksum}.qcow2", false
    )])
    error_message = "Register verified AMD64 QCOW2 artifacts by SHA-256 using matching content-addressed HTTPS URLs."
  }
}

variable "selected_image" {
  description = "SHA-256 catalog key for new VPSs. Each existing node requires its birth key to stay in the catalog."
  type        = string
  nullable    = false
}

variable "nodes" {
  description = "Stable VPS names. The native provider has no independently attachable disk contract."
  type        = any
  nullable    = false

  validation {
    condition     = try(alltrue([for node in values(var.nodes) : try(node.data_disk == null, true)]), false)
    error_message = "Dedicated disks are held pending a qualified Contabo storage contract."
  }
}

variable "machine_configurations" {
  description = "Sensitive raw Talos MachineConfigs by hostname. NoCloud user data is used only after qualification."
  type        = map(string)
  sensitive   = true
  nullable    = false
}

variable "prefixes" {
  description = "Explicit IPv4 and IPv6 CIDRs in kubespan_ingress."
  type        = map(set(string))
  nullable    = false
}

variable "qualification" {
  description = "Reviewed Phase 4 receipt IDs with their authenticated account or exact configuration subject."
  type = object({
    custom_images_addon = optional(object({ receipt = string, account_id = string }))
    first_boot_guard    = optional(object({ receipt = string, subject_sha256 = string }))
    delivery            = optional(object({ receipt = string, subject_sha256 = string }))
  })
  default  = {}
  nullable = false
}

locals {
  placement = {
    scope  = var.pool.scope
    pool   = var.pool.name
    region = var.pool.region
    target = var.target
  }
  subject = {
    placement = local.placement
    image     = var.selected_image
  }
  subject_sha256 = sha256(jsonencode(local.subject))
  pending = [
    for requirement, supplied in {
      custom_images_addon = var.qualification.custom_images_addon != null
      first_boot_guard    = var.qualification.first_boot_guard != null
      configuration_path  = var.qualification.delivery != null
    } : requirement if !supplied
  ]
  qualified = length(local.pending) == 0
  admission = local.qualified ? { subject = local.subject, receipts = var.qualification } : null
}

module "contract" {
  source = "../talos-vps-pool-inputs"

  pool                   = var.pool
  nodes                  = var.nodes
  machine_configurations = var.machine_configurations
  platform               = "nocloud"
  images                 = var.images
  selected_image         = var.selected_image
  flows                  = ["kubespan_ingress"]
  prefixes               = var.prefixes
}

resource "terraform_data" "qualification" {
  input = local.admission

  lifecycle {
    ignore_changes = [input]

    precondition {
      condition = alltrue([
        var.qualification.custom_images_addon == null ? true : try(
          trimspace(var.qualification.custom_images_addon.receipt) != "" &&
          var.qualification.custom_images_addon.account_id == var.target.account_id, false
        ),
        var.qualification.first_boot_guard == null ? true : try(
          trimspace(var.qualification.first_boot_guard.receipt) != "" &&
          var.qualification.first_boot_guard.subject_sha256 == local.subject_sha256, false
        ),
        var.qualification.delivery == null ? true : try(
          trimspace(var.qualification.delivery.receipt) != "" &&
          var.qualification.delivery.subject_sha256 == local.subject_sha256, false
        ),
      ])
      error_message = "Contabo qualification receipts must match the admitted account and exact first-boot and delivery subject."
    }
    postcondition {
      condition     = jsonencode(self.input) == jsonencode(local.admission)
      error_message = "Changing applied Contabo qualification requires explicitly replacing the qualification marker in a separately reviewed plan."
    }
  }
}

resource "contabo_image" "talos" {
  for_each = local.qualified ? nonsensitive(toset(keys(var.images))) : toset([])

  depends_on = [terraform_data.qualification]

  name        = "talos-${each.key}"
  description = "Talos ${var.images[each.key].version} ${var.images[each.key].profile} ${var.images[each.key].schematic}"
  version     = var.images[each.key].version
  image_url   = var.images[each.key].url
  os_type     = "Linux"
}

resource "terraform_data" "birth_image" {
  for_each = local.qualified ? module.contract.node_names : toset([])
  input    = local.subject

  lifecycle {
    ignore_changes = [input]
  }
}

resource "contabo_instance" "node" {
  for_each = local.qualified ? module.contract.node_names : toset([])

  display_name = each.key
  region       = var.pool.region
  product_id   = var.target.product_id
  image_id     = try(contabo_image.talos[terraform_data.birth_image[each.key].input.image].id, null)
  user_data    = var.target.delivery_mode == "nocloud" ? base64encode(module.contract.machine_configurations[each.key]) : null

  lifecycle {
    ignore_changes       = [image_id, user_data]
    replace_triggered_by = [terraform_data.birth_image[each.key]]

    precondition {
      condition     = jsonencode(terraform_data.birth_image[each.key].input.placement) == jsonencode(local.placement)
      error_message = "Use new Contabo node identities for a reviewed change in placement or delivery mode."
    }
    precondition {
      condition = try(
        contabo_image.talos[terraform_data.birth_image[each.key].input.image].status == "downloaded" &&
        contabo_image.talos[terraform_data.birth_image[each.key].input.image].format == "qcow" &&
        !contabo_image.talos[terraform_data.birth_image[each.key].input.image].standard_image, false
      )
      error_message = "Keep the downloaded custom QCOW2 birth image registered until its last VPS retires."
    }
  }
}

resource "contabo_firewall" "pool" {
  count = local.qualified ? 1 : 0

  name         = "${var.pool.scope}-${var.pool.name}"
  status       = "active"
  instance_ids = toset([for node in contabo_instance.node : tonumber(node.id)])

  rules {
    dynamic "inbound" {
      for_each = module.contract.rules
      content {
        action     = "accept"
        status     = "active"
        protocol   = inbound.value.protocol
        dest_ports = [tostring(inbound.value.port)]
        src_cidr {
          ipv4 = toset([for cidr in inbound.value.cidrs : cidr if !strcontains(cidr, ":")])
          ipv6 = toset([for cidr in inbound.value.cidrs : cidr if strcontains(cidr, ":")])
        }
      }
    }
  }
}

output "activation" {
  description = "Whether supplied Phase 4 receipts allow resources, and the prerequisites still holding activation."
  value = {
    status         = local.qualified ? "qualified" : "held"
    pending        = local.pending
    subject_sha256 = local.subject_sha256
  }
}

output "nodes" {
  description = "VPS identities and provider-assigned underlay addresses by hostname after firewall attachment."
  value = {
    for name, node in contabo_instance.node : name => {
      id   = node.id
      ipv4 = try(node.ip_config[0].v4[0].ip, null)
      ipv6 = try(node.ip_config[0].v6[0].ip, null)
    }
  }
  depends_on = [contabo_firewall.pool]
}

output "firewall_id" {
  description = "Contabo firewall identity when the pool is qualified."
  value       = one(contabo_firewall.pool[*].id)
}
