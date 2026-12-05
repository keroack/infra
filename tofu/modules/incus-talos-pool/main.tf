terraform {
  required_version = ">= 1.13.11"

  required_providers {
    incus = {
      source  = "lxc/incus"
      version = "~> 1.2.1"
    }
  }
}

variable "target" {
  description = "The caller's explicit Incus remote, instance project, dedicated profile, managed bridge and storage pool."
  type = object({
    remote  = string
    project = string
    profile = string
    bridge  = string
    pool    = string
  })
  nullable = false

  validation {
    condition = (
      alltrue([for name in values(var.target) : can(regex("^[a-zA-Z0-9][a-zA-Z0-9_.-]*$", name))]) &&
      var.target.project != "default" && var.target.profile != "default"
    )
    error_message = "Incus requires a named remote, dedicated project and profile, bridge and storage pool."
  }
}

variable "nodes" {
  description = "Stable VM names with immutable local image fingerprints, MACs, CPU, RAM and root size, optional per-node Incus target overrides, static eth0 IPs, NAT TCP proxy devices (requiring a dedicated project with features.networks=false on a managed bridge where the guest configures the matching static address), physical VFIO GPU and companion PCI devices, plus a separate whole block volume for each admitted data consumer."
  type = map(object({
    image       = string
    mac         = string
    cpus        = number
    memory_mib  = number
    root_gib    = number
    ipv4        = optional(string)
    ipv6        = optional(string)
    target      = optional(object({ remote = string, project = string, profile = string, bridge = string, pool = string }))
    proxies     = optional(map(object({ listen = string, connect = string })), {})
    gpu_devices = optional(map(object({ gputype = string, pci = string })), {})
    pci_devices = optional(map(object({ address = string })), {})
    data_disk   = optional(object({ name = string, size_gib = number, pool = optional(string) }))
  }))
  nullable = false

  validation {
    condition = alltrue([for name, node in var.nodes : try(
      can(regex("^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$", name)) &&
      can(regex("^[0-9a-f]{64}$", node.image)) &&
      can(regex("^(?i)[0-9a-f][02468ace](:[0-9a-f]{2}){5}$", node.mac)) &&
      alltrue([for size in [node.cpus, node.memory_mib, node.root_gib] : size > 0 && size == floor(size)]) &&
      (node.target == null || (
        alltrue([for value in values(node.target) : can(regex("^[a-zA-Z0-9][a-zA-Z0-9_.-]*$", value))]) &&
        node.target.project != "default" && node.target.profile != "default"
      )) &&
      (node.ipv4 == null || (!strcontains(node.ipv4, ":") && cidrhost("${node.ipv4}/32", 0) == node.ipv4 && node.ipv4 != "0.0.0.0")) &&
      (node.ipv6 == null || (
        strcontains(node.ipv6, ":") &&
        (!strcontains(node.ipv6, ".") || cidrhost("${element(split(":", node.ipv6), length(split(":", node.ipv6)) - 1)}/32", 0) == element(split(":", node.ipv6), length(split(":", node.ipv6)) - 1)) &&
        strcontains(cidrhost("${node.ipv6}/128", 0), ":") &&
        cidrhost("${node.ipv6}/128", 0) != "::"
      )) &&
      (length(node.proxies) == 0 || node.ipv4 != null || node.ipv6 != null) &&
      alltrue([for proxy_name, proxy in node.proxies :
        can(regex("^[a-zA-Z0-9][a-zA-Z0-9_.-]*$", proxy_name)) &&
        !contains(["root", "eth0", "seed", "data"], proxy_name) &&
        startswith(proxy.listen, "tcp:[") == startswith(proxy.connect, "tcp:[") &&
        (startswith(proxy.listen, "tcp:[") ? alltrue([
          for pair in [{
            l = regex("^tcp:\\[([^\\[\\][:space:]]+)\\]:([1-9][0-9]*)$", proxy.listen)
            c = regex("^tcp:\\[([^\\[\\][:space:]]+)\\]:([1-9][0-9]*)$", proxy.connect)
            }] : (
            tonumber(pair.l[1]) <= 65535 && tonumber(pair.c[1]) <= 65535 &&
            strcontains(pair.l[0], ":") &&
            (!strcontains(pair.l[0], ".") || cidrhost("${element(split(":", pair.l[0]), length(split(":", pair.l[0])) - 1)}/32", 0) == element(split(":", pair.l[0]), length(split(":", pair.l[0])) - 1)) &&
            strcontains(cidrhost("${pair.l[0]}/128", 0), ":") &&
            cidrhost("${pair.l[0]}/128", 0) != "::" &&
            strcontains(pair.c[0], ":") &&
            (!strcontains(pair.c[0], ".") || cidrhost("${element(split(":", pair.c[0]), length(split(":", pair.c[0])) - 1)}/32", 0) == element(split(":", pair.c[0]), length(split(":", pair.c[0])) - 1)) &&
            strcontains(cidrhost("${pair.c[0]}/128", 0), ":") &&
            node.ipv6 != null &&
            cidrhost("${pair.c[0]}/128", 0) == cidrhost("${node.ipv6}/128", 0)
          )
          ]) : alltrue([
          for pair in [{
            l = regex("^tcp:([^:\\[\\][:space:]]+):([1-9][0-9]*)$", proxy.listen)
            c = regex("^tcp:([^:\\[\\][:space:]]+):([1-9][0-9]*)$", proxy.connect)
            }] : (
            tonumber(pair.l[1]) <= 65535 && tonumber(pair.c[1]) <= 65535 &&
            cidrhost("${pair.l[0]}/32", 0) == pair.l[0] &&
            pair.l[0] != "0.0.0.0" &&
            cidrhost("${pair.c[0]}/32", 0) == pair.c[0] &&
            node.ipv4 != null &&
            pair.c[0] == node.ipv4
          )
        ]))
      ]) &&
      alltrue([for dev_name, dev in node.gpu_devices :
        can(regex("^[a-zA-Z0-9][a-zA-Z0-9_.-]*$", dev_name)) &&
        !contains(["root", "eth0", "seed", "data"], dev_name) &&
        dev.gputype == "physical" &&
        can(regex("^[0-9a-f]{4}:[0-9a-f]{2}:[0-9a-f]{2}\\.[0-7]$", dev.pci))
      ]) &&
      alltrue([for dev_name, dev in node.pci_devices :
        can(regex("^[a-zA-Z0-9][a-zA-Z0-9_.-]*$", dev_name)) &&
        !contains(["root", "eth0", "seed", "data"], dev_name) &&
        can(regex("^[0-9a-f]{4}:[0-9a-f]{2}:[0-9a-f]{2}\\.[0-7]$", dev.address))
      ]) &&
      length(distinct(concat(keys(node.proxies), keys(node.gpu_devices), keys(node.pci_devices)))) ==
      length(node.proxies) + length(node.gpu_devices) + length(node.pci_devices) &&
      (node.data_disk == null ? true : (
        can(regex("^[a-zA-Z0-9][a-zA-Z0-9_.-]*$", node.data_disk.name)) &&
        node.data_disk.size_gib > 0 && node.data_disk.size_gib == floor(node.data_disk.size_gib) &&
        (node.data_disk.pool == null || can(regex("^[a-zA-Z0-9][a-zA-Z0-9_.-]*$", node.data_disk.pool)))
      )), false
    )])
    error_message = "Each VM needs a valid name, exact local image SHA-256, unicast MAC, positive integer sizes, valid optional per-node target override (dedicated project and profile), valid optional static non-mapped IPv4/IPv6 addresses, non-colliding non-reserved device names for TCP NAT proxies, physical GPU devices and canonical lowercase PCI BDF devices, and valid storage pool names."
  }

  validation {
    condition = try(
      length(distinct([for node in var.nodes : lower(node.mac)])) == length(var.nodes) &&
      length(distinct([for node in var.nodes : node.data_disk.name if node.data_disk != null])) ==
      length([for node in var.nodes : node.data_disk if node.data_disk != null]) &&
      length(distinct([for node in var.nodes : node.ipv4 if node.ipv4 != null])) ==
      length([for node in var.nodes : node.ipv4 if node.ipv4 != null]) &&
      length(distinct([for node in var.nodes : cidrhost("${node.ipv6}/128", 0) if node.ipv6 != null])) ==
      length([for node in var.nodes : node.ipv6 if node.ipv6 != null]) &&
      length(distinct(flatten([for node in var.nodes : [for p in values(node.proxies) :
        startswith(p.listen, "tcp:[")
        ? "ipv6:${cidrhost("${regex("^tcp:\\[([^\\[\\][:space:]]+)\\]:([1-9][0-9]*)$", p.listen)[0]}/128", 0)}:${tonumber(regex("^tcp:\\[([^\\[\\][:space:]]+)\\]:([1-9][0-9]*)$", p.listen)[1])}"
        : "ipv4:${regex("^tcp:([^:\\[\\][:space:]]+):([1-9][0-9]*)$", p.listen)[0]}:${tonumber(regex("^tcp:([^:\\[\\][:space:]]+):([1-9][0-9]*)$", p.listen)[1])}"
      ]]))) ==
      length(flatten([for node in var.nodes : values(node.proxies)])) &&
      length(distinct(flatten([for node in var.nodes : [
        for bdf in concat(
          [for g in values(node.gpu_devices) : g.pci],
          [for p in values(node.pci_devices) : p.address],
        ) : "${node.target != null ? node.target.remote : var.target.remote}:${bdf}"
      ]]))) ==
      length(flatten([for node in var.nodes : concat(
        [for g in values(node.gpu_devices) : g.pci],
        [for p in values(node.pci_devices) : p.address],
      )])), false
    )
    error_message = "MAC addresses, static IPv4/IPv6 addresses, normalized proxy listen endpoints, separate storage volume names and per-remote PCI BDFs must be unique within the pool."
  }
}

variable "running" {
  description = "Desired VM power for the pool. Stopping retains its VMs, root disks and attached block storage."
  type        = bool
  nullable    = false
}

variable "machine_configurations" {
  description = "Sensitive, raw Talos machine configurations keyed by exactly the VM names."
  type        = map(string)
  sensitive   = true
  nullable    = false

  validation {
    condition = (
      toset(keys(var.machine_configurations)) == toset(keys(var.nodes)) &&
      alltrue([for configuration in values(var.machine_configurations) : can(regex("^version: v1alpha1[ \t]*\r?\n", trimspace(configuration)))])
    )
    error_message = "Pass one raw Talos machine configuration per named VM."
  }
}

locals {
  node_targets = { for name, node in var.nodes : name => node.target != null ? node.target : var.target }
}

resource "incus_storage_volume" "data" {
  for_each     = { for name, node in var.nodes : name => node.data_disk if node.data_disk != null }
  remote       = local.node_targets[each.key].remote
  project      = local.node_targets[each.key].project
  pool         = coalesce(each.value.pool, local.node_targets[each.key].pool)
  name         = each.value.name
  type         = "custom"
  content_type = "block"
  config       = { size = "${each.value.size_gib}GiB" }
}

resource "incus_instance" "node" {
  for_each  = var.nodes
  remote    = local.node_targets[each.key].remote
  project   = local.node_targets[each.key].project
  profiles  = [local.node_targets[each.key].profile]
  name      = each.key
  type      = "virtual-machine"
  image     = each.value.image
  running   = var.running
  ephemeral = false

  config = {
    "boot.autostart"       = "false"
    "security.guestapi"    = "false"
    "security.secureboot"  = "false"
    "limits.cpu"           = tostring(each.value.cpus)
    "limits.memory"        = "${each.value.memory_mib}MiB"
    "cloud-init.user-data" = var.machine_configurations[each.key]
  }

  device {
    name       = "root"
    type       = "disk"
    properties = { path = "/", pool = local.node_targets[each.key].pool, size = "${each.value.root_gib}GiB" }
  }

  device {
    name = "eth0"
    type = "nic"
    properties = merge(
      { network = local.node_targets[each.key].bridge, hwaddr = lower(each.value.mac) },
      each.value.ipv4 == null ? {} : { "ipv4.address" = each.value.ipv4 },
      each.value.ipv6 == null ? {} : { "ipv6.address" = each.value.ipv6 },
    )
  }

  device {
    name       = "seed"
    type       = "disk"
    properties = { source = "cloud-init:config" }
  }

  dynamic "device" {
    for_each = each.value.data_disk == null ? [] : [incus_storage_volume.data[each.key]]
    content {
      name       = "data"
      type       = "disk"
      properties = { pool = device.value.pool, source = device.value.name }
    }
  }

  dynamic "device" {
    for_each = each.value.proxies
    content {
      name = device.key
      type = "proxy"
      properties = {
        listen  = device.value.listen
        connect = device.value.connect
        nat     = "true"
      }
    }
  }

  dynamic "device" {
    for_each = each.value.gpu_devices
    content {
      name = device.key
      type = "gpu"
      properties = {
        gputype = device.value.gputype
        pci     = device.value.pci
      }
    }
  }

  dynamic "device" {
    for_each = each.value.pci_devices
    content {
      name = device.key
      type = "pci"
      properties = {
        address = device.value.address
      }
    }
  }

  lifecycle {
    # Existing Talos machines upgrade in place. The fingerprint selects only newly created roots.
    ignore_changes = [image]
  }
}

output "node_names" {
  description = "Incus VM identities keyed by stable hostname, for the caller's authenticated readiness check after it starts the selected VM."
  value       = { for name, instance in incus_instance.node : name => instance.name }
}
