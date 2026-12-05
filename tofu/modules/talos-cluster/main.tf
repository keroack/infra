terraform {
  required_version = ">= 1.13.11"

  required_providers {
    talos = {
      source  = "siderolabs/talos"
      version = "~> 0.12.0"
    }
  }
}

variable "cluster" {
  description = "The cluster name, pinned version contracts, API and discovery URLs, dual-stack network ranges, control-plane scheduling intent and optional low-memory Talos and Kubernetes tuning (api_server with its memory request, controller_manager, scheduler, etcd, oom and kubelet)."
  type = object({
    name                      = string
    endpoint                  = string
    talos_version             = string
    kubernetes_version        = string
    discovery_endpoint        = string
    pod_cidrs                 = object({ ipv4 = string, ipv6 = string })
    service_cidrs             = object({ ipv4 = string, ipv6 = string })
    schedulable_control_plane = optional(bool, false)
    api_server = optional(object({
      gomemlimit                     = optional(string)
      gogc                           = optional(number)
      max_requests_inflight          = optional(number)
      max_mutating_requests_inflight = optional(number)
      event_ttl                      = optional(string)
      memory_request                 = optional(string)
    }))
    controller_manager = optional(object({
      gomemlimit                  = optional(string)
      gogc                        = optional(number)
      leader_elect_lease_duration = optional(string)
      leader_elect_renew_deadline = optional(string)
      leader_elect_retry_period   = optional(string)
    }))
    scheduler = optional(object({
      gomemlimit                  = optional(string)
      gogc                        = optional(number)
      leader_elect_lease_duration = optional(string)
      leader_elect_renew_deadline = optional(string)
      leader_elect_retry_period   = optional(string)
    }))
    etcd = optional(object({
      auto_compaction_mode      = optional(string)
      auto_compaction_retention = optional(string)
      quota_backend_bytes       = optional(number)
    }))
    oom = optional(object({
      sample_interval           = optional(string)
      trigger_expression        = optional(string)
      cgroup_ranking_expression = optional(string)
    }))
    kubelet = optional(object({
      system_reserved_memory = optional(string)
      kube_reserved_memory   = optional(string)
      eviction_hard_memory   = optional(string)
      image_gc_high_percent  = optional(number)
      image_gc_low_percent   = optional(number)
      crash_loop_backoff_max = optional(string)
    }))
  })
  nullable = false

  validation {
    condition = try(
      length(trimspace(var.cluster.name)) > 0 &&
      can(regex("^https://[^/[:space:]]+/?$", var.cluster.endpoint)) &&
      can(regex("^https?://[^/[:space:]]+/?$", var.cluster.discovery_endpoint)) &&
      can(regex("^v1\\.14\\.[0-9]+$", var.cluster.talos_version)) &&
      can(regex("^[0-9]+\\.[0-9]+\\.[0-9]+$", var.cluster.kubernetes_version)), false
    )
    error_message = "Supply explicit Kubernetes and discovery URLs, a Talos v1.14 patch contract and a Kubernetes patch version."
  }

  validation {
    condition = alltrue([for cidrs in [var.cluster.pod_cidrs, var.cluster.service_cidrs] :
      can(cidrnetmask(cidrs.ipv4)) && can(cidrhost(cidrs.ipv6, 0)) && try(strcontains(cidrs.ipv6, ":"), false)
    ])
    error_message = "Pod and Service ranges each need an IPv4 CIDR and an IPv6 CIDR."
  }

  validation {
    condition = alltrue([for tuning in [
      var.cluster.api_server == null ? null : { gomemlimit = var.cluster.api_server.gomemlimit, gogc = var.cluster.api_server.gogc },
      var.cluster.controller_manager,
      var.cluster.scheduler,
      ] : try(tuning == null || (
        (tuning.gomemlimit == null || (
          can(regex("^[1-9][0-9]*(MiB|GiB)$", tuning.gomemlimit)) && (
            endswith(tuning.gomemlimit, "MiB")
            ? tonumber(trimsuffix(tuning.gomemlimit, "MiB")) <= 1048576
            : tonumber(trimsuffix(tuning.gomemlimit, "GiB")) <= 1024
          )
        )) &&
        (tuning.gogc == null || (tuning.gogc >= 10 && tuning.gogc <= 500 && tuning.gogc == floor(tuning.gogc)))
      ), false)
    ])
    error_message = "Optional api_server, controller_manager and scheduler Go tuning requires gomemlimit (1..1048576MiB or 1..1024GiB) and integer gogc in 10..500."
  }

  validation {
    condition = alltrue([for tuning in [var.cluster.controller_manager, var.cluster.scheduler] : try(tuning == null || (
      tuning.leader_elect_lease_duration == null && tuning.leader_elect_renew_deadline == null && tuning.leader_elect_retry_period == null
      ) || (
      alltrue([for duration in [tuning.leader_elect_lease_duration, tuning.leader_elect_renew_deadline, tuning.leader_elect_retry_period] : can(regex("^[1-9][0-9]{0,4}s$", duration))]) &&
      tonumber(trimsuffix(tuning.leader_elect_lease_duration, "s")) > tonumber(trimsuffix(tuning.leader_elect_renew_deadline, "s")) &&
      tonumber(trimsuffix(tuning.leader_elect_renew_deadline, "s")) > 1.2 * tonumber(trimsuffix(tuning.leader_elect_retry_period, "s"))
    ), false)])
    error_message = "Optional controller_manager and scheduler leader election sets leader_elect_lease_duration, leader_elect_renew_deadline and leader_elect_retry_period together in whole seconds (1s..99999s), with lease > renew deadline > 1.2 x retry period, which client-go's leader election requires."
  }

  validation {
    condition = try(var.cluster.api_server == null || (
      (var.cluster.api_server.max_requests_inflight == null || (var.cluster.api_server.max_requests_inflight >= 1 && var.cluster.api_server.max_requests_inflight <= 100000 && var.cluster.api_server.max_requests_inflight == floor(var.cluster.api_server.max_requests_inflight))) &&
      (var.cluster.api_server.max_mutating_requests_inflight == null || (var.cluster.api_server.max_mutating_requests_inflight >= 1 && var.cluster.api_server.max_mutating_requests_inflight <= 100000 && var.cluster.api_server.max_mutating_requests_inflight == floor(var.cluster.api_server.max_mutating_requests_inflight))) &&
      (var.cluster.api_server.event_ttl == null || (
        length(var.cluster.api_server.event_ttl) > 0 &&
        can(regex("^([1-9][0-9]{0,3}h)?([1-9][0-9]{0,4}m)?([1-9][0-9]{0,5}s)?$", var.cluster.api_server.event_ttl))
      )) &&
      (var.cluster.api_server.memory_request == null || (
        can(regex("^[1-9][0-9]*(Mi|Gi)$", var.cluster.api_server.memory_request)) &&
        tonumber(trimsuffix(trimsuffix(var.cluster.api_server.memory_request, "Mi"), "Gi")) <= (endswith(var.cluster.api_server.memory_request, "Gi") ? 1024 : 1048576)
      ))
    ), false)
    error_message = "Optional api_server settings require integer inflight limits in 1..100000, a positive bounded h/m/s Go duration for event_ttl and a memory_request in Kubernetes Mi or Gi (1..1048576Mi or 1..1024Gi), not Go's MiB or GiB."
  }

  validation {
    condition = try(var.cluster.etcd == null || (
      (var.cluster.etcd.auto_compaction_mode == null || (
        contains(["periodic", "revision"], var.cluster.etcd.auto_compaction_mode) &&
        var.cluster.etcd.auto_compaction_retention != null
      )) &&
      (var.cluster.etcd.auto_compaction_retention == null || (
        var.cluster.etcd.auto_compaction_mode == "revision"
        ? can(regex("^[1-9][0-9]{0,7}$", var.cluster.etcd.auto_compaction_retention))
        : (
          length(var.cluster.etcd.auto_compaction_retention) > 0 &&
          can(regex("^([1-9][0-9]{0,3}h)?([1-9][0-9]{0,4}m)?([1-9][0-9]{0,5}s)?$", var.cluster.etcd.auto_compaction_retention))
        )
      )) &&
      (var.cluster.etcd.quota_backend_bytes == null || (
        var.cluster.etcd.quota_backend_bytes >= 134217728 &&
        var.cluster.etcd.quota_backend_bytes <= 8589934592 &&
        var.cluster.etcd.quota_backend_bytes == floor(var.cluster.etcd.quota_backend_bytes)
      ))
    ), false)
    error_message = "Optional etcd tuning requires auto_compaction_mode in [periodic, revision] paired with auto_compaction_retention (positive h/m/s Go duration for periodic or 1..99999999 integer for revision) and integer quota_backend_bytes in 134217728..8589934592 (128 MiB..8 GiB)."
  }

  validation {
    condition = try(var.cluster.oom == null || (
      (var.cluster.oom.sample_interval == null || can(regex("^([1-9][0-9]{0,2}m([1-9][0-9]{0,3}s)?([1-9][0-9]{0,4}ms)?|[1-9][0-9]{0,3}s([1-9][0-9]{0,4}ms)?|[1-9][0-9]{0,4}ms)$", var.cluster.oom.sample_interval))) &&
      alltrue([for expr in [
        var.cluster.oom.trigger_expression,
        var.cluster.oom.cgroup_ranking_expression,
        ] : expr == null || (
        length(trimspace(expr)) > 0 &&
        length(expr) <= 1024 &&
        !can(regex("[\\x00-\\x1f\\x7f\u0085\u2028\u2029]", expr))
        )
      ])
    ), false)
    error_message = "Optional oom tuning requires a positive bounded m/s/ms sample_interval and single-line non-empty CEL expressions (<= 1024 chars, no control characters)."
  }

  validation {
    condition = try(var.cluster.kubelet == null || (
      alltrue([for quantity in [
        var.cluster.kubelet.system_reserved_memory,
        var.cluster.kubelet.kube_reserved_memory,
        var.cluster.kubelet.eviction_hard_memory,
        ] : quantity == null || (
        can(regex("^[1-9][0-9]*(Mi|Gi)$", quantity)) && (
          endswith(quantity, "Mi")
          ? tonumber(trimsuffix(quantity, "Mi")) <= 1048576
          : tonumber(trimsuffix(quantity, "Gi")) <= 1024
        )
        )
      ]) &&
      ((var.cluster.kubelet.image_gc_high_percent == null) == (var.cluster.kubelet.image_gc_low_percent == null)) &&
      (var.cluster.kubelet.image_gc_high_percent == null || (
        var.cluster.kubelet.image_gc_low_percent >= 1 &&
        var.cluster.kubelet.image_gc_high_percent <= 100 &&
        var.cluster.kubelet.image_gc_low_percent < var.cluster.kubelet.image_gc_high_percent &&
        var.cluster.kubelet.image_gc_low_percent == floor(var.cluster.kubelet.image_gc_low_percent) &&
        var.cluster.kubelet.image_gc_high_percent == floor(var.cluster.kubelet.image_gc_high_percent)
      )) &&
      (var.cluster.kubelet.crash_loop_backoff_max == null || (
        can(regex("^[1-9][0-9]{0,2}s$", var.cluster.kubelet.crash_loop_backoff_max)) &&
        tonumber(trimsuffix(var.cluster.kubelet.crash_loop_backoff_max, "s")) <= 300
      ))
    ), false)
    error_message = "Optional kubelet tuning requires Kubernetes Mi/Gi memory quantities (1..1048576Mi or 1..1024Gi), paired integer image GC thresholds with 0 < image_gc_low_percent < image_gc_high_percent <= 100 and a crash_loop_backoff_max in whole seconds (1s..300s)."
  }
}

variable "nodes" {
  description = "Stable hostnames mapped to their Talos role, optional Kubernetes labels/taints, directory or dedicated disk volumes (on workers and schedulable control planes), optional per-node kubelet memory reservations, dual-stack node IP subnets, sysctls, seccomp profiles, kernel modules and, where needed, a MAC-bound static dual-stack link with declared routes."
  type = map(object({
    role              = string
    labels            = optional(map(string), {})
    taints            = optional(map(string), {})
    directory_volumes = optional(list(string), [])
    disk_volumes = optional(map(object({
      symlink_suffix = optional(string)
      serial         = optional(string)
      wwid           = optional(string)
      model          = optional(string)
      min_size_gib   = optional(number)
      filesystem     = optional(string, "ext4")
      grow           = optional(bool, false)
    })), {})
    kubelet = optional(object({
      system_reserved_memory = optional(string)
      kube_reserved_memory   = optional(string)
      eviction_hard_memory   = optional(string)
    }))
    node_ip_subnets  = optional(list(string), [])
    cert_sans        = optional(list(string), [])
    sysctls          = optional(map(string), {})
    seccomp_profiles = optional(map(string), {})
    kernel_modules   = optional(list(string), [])
    network = optional(object({
      mac         = string
      addresses   = object({ ipv4 = string, ipv6 = string })
      routes      = optional(list(object({ destination = optional(string), gateway = string })), [])
      nameservers = optional(list(string), [])
    }))
  }))
  nullable = false

  validation {
    condition = alltrue([for name, node in var.nodes : try(
      can(regex("^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$", name)) &&
      contains(["controlplane", "worker"], node.role), false
    )])
    error_message = "Every stable node hostname needs an explicit controlplane or worker role."
  }

  validation {
    condition = alltrue([for node in var.nodes : try(node.network == null || (
      can(regex("^(?i)[0-9a-f][02468ace](:[0-9a-f]{2}){5}$", node.network.mac)) &&
      can(cidrnetmask(node.network.addresses.ipv4)) &&
      can(cidrhost(node.network.addresses.ipv6, 0)) && strcontains(node.network.addresses.ipv6, ":") &&
      alltrue([for route in node.network.routes :
        try(can(cidrhost("${route.gateway}/${strcontains(route.gateway, ":") ? 128 : 32}", 0)) && (
          route.destination == null ? true : (
            can(cidrhost(route.destination, 0)) && !endswith(route.destination, "/0") &&
            strcontains(route.gateway, ":") == strcontains(route.destination, ":")
          )
        ), false)
      ]) &&
      alltrue([for ns in node.network.nameservers :
        try(
          strcontains(ns, ":")
          ? (
            can(cidrhost("${ns}/128", 0)) &&
            (!strcontains(ns, ".") || cidrhost("${element(split(":", ns), length(split(":", ns)) - 1)}/32", 0) == element(split(":", ns), length(split(":", ns)) - 1))
          )
          : cidrhost("${ns}/32", 0) == ns,
          false
        )
      ]) &&
      length(distinct(node.network.nameservers)) == length(node.network.nameservers)
    ), false)])
    error_message = "Static links need a unicast MAC, both address families, same-family route destinations and gateways, and distinct canonical IPv4/IPv6 nameservers."
  }

  validation {
    condition = alltrue([for node in var.nodes : try(
      alltrue([for name in node.directory_volumes : can(regex("^[A-Za-z0-9-]{1,34}$", name))]) &&
      length(distinct(node.directory_volumes)) == length(node.directory_volumes), false
    )])
    error_message = "Each node's directory volume names must be distinct and contain 1 to 34 ASCII letters, digits or hyphens."
  }

  validation {
    condition = alltrue([for node in var.nodes : try(
      (length(node.disk_volumes) == 0 || node.role == "worker" || var.cluster.schedulable_control_plane) &&
      length(setintersection(toset(node.directory_volumes), toset(keys(node.disk_volumes)))) == 0 &&
      alltrue([for name, vol in node.disk_volumes :
        can(regex("^[A-Za-z0-9-]{1,34}$", name)) &&
        length(compact([vol.symlink_suffix, vol.serial, vol.wwid, vol.model])) > 0 &&
        (vol.symlink_suffix == null || can(regex("^[A-Za-z0-9._-]+$", vol.symlink_suffix))) &&
        (vol.serial == null || can(regex("^[A-Za-z0-9._:-]+$", vol.serial))) &&
        (vol.wwid == null || can(regex("^[A-Za-z0-9._:-]+$", vol.wwid))) &&
        (vol.model == null || can(regex("^[A-Za-z0-9][A-Za-z0-9 ._-]{0,127}$", vol.model))) &&
        contains(["ext4", "xfs", "btrfs"], vol.filesystem) &&
        (vol.min_size_gib == null || (vol.min_size_gib > 0 && vol.min_size_gib == floor(vol.min_size_gib)))
      ]), false
    )])
    error_message = "Dedicated disk volumes belong only on workers or schedulable control planes, need distinct 1-to-34-character names without directory collisions, at least one typed disk identity field (symlink_suffix, serial, wwid or model) with safe characters, an ext4/xfs/btrfs filesystem and a positive integer min_size_gib."
  }

  validation {
    condition = alltrue([for node in var.nodes : try(node.kubelet == null || alltrue([
      for quantity in [
        node.kubelet.system_reserved_memory,
        node.kubelet.kube_reserved_memory,
        node.kubelet.eviction_hard_memory,
        ] : quantity == null || (
        can(regex("^[1-9][0-9]*(Mi|Gi)$", quantity)) && (
          endswith(quantity, "Mi")
          ? tonumber(trimsuffix(quantity, "Mi")) <= 1048576
          : tonumber(trimsuffix(quantity, "Gi")) <= 1024
        )
      )
    ]), false)])
    error_message = "Optional node kubelet overrides require Kubernetes Mi/Gi memory quantities (1..1048576Mi or 1..1024Gi)."
  }

  validation {
    condition = alltrue([for node in var.nodes : try(
      (length(node.taints) == 0 || node.role == "worker") &&
      alltrue([for key, value in node.labels :
        can(regex("^([a-z0-9]([-a-z0-9]*[a-z0-9])?(\\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*/)?[A-Za-z0-9]([-A-Za-z0-9_.]*[A-Za-z0-9])?$", key)) &&
        can(regex("^([A-Za-z0-9]([-A-Za-z0-9_.]*[A-Za-z0-9])?)?$", value))
      ]) &&
      alltrue([for key, value in node.taints :
        can(regex("^([a-z0-9]([-a-z0-9]*[a-z0-9])?(\\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*/)?[A-Za-z0-9]([-A-Za-z0-9_.]*[A-Za-z0-9])?$", key)) &&
        can(regex("^[^:]*:(NoSchedule|PreferNoSchedule|NoExecute)$", value))
      ]), false
    )])
    error_message = "Node labels require valid Kubernetes keys/values; explicit node taints belong only on workers in value:Effect format."
  }

  validation {
    condition = alltrue([for node in var.nodes : try(
      alltrue([for cidr in node.node_ip_subnets : can(cidrhost(cidr, 0))]) &&
      length(distinct(node.node_ip_subnets)) == length(node.node_ip_subnets), false
    )])
    error_message = "Explicit node_ip_subnets must be distinct valid IPv4 or IPv6 CIDRs."
  }

  validation {
    condition = alltrue([for node in var.nodes : try(
      alltrue([for san in node.cert_sans :
        try(
          strcontains(san, ":")
          ? (
            can(cidrhost("${san}/128", 0)) &&
            (!strcontains(san, ".") || cidrhost("${element(split(":", san), length(split(":", san)) - 1)}/32", 0) == element(split(":", san), length(split(":", san)) - 1))
          )
          : (
            try(cidrhost("${san}/32", 0) == san, false) || (
              can(regex("^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?(\\.[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?)+$", san)) &&
              can(regex("[A-Za-z]", element(split(".", san), length(split(".", san)) - 1)))
            )
          ),
          false
        )
      ]) &&
      length(distinct(node.cert_sans)) == length(node.cert_sans), false
    )])
    error_message = "Node cert_sans must be distinct canonical IPv4/IPv6 addresses or ASCII dotted DNS hostnames."
  }

  validation {
    condition = alltrue([for node in var.nodes : try(
      alltrue([for key, value in node.sysctls :
        can(regex("^[a-z0-9_]+(\\.[a-z0-9_-]+)+$", key)) && length(trimspace(value)) > 0
      ]), false
    )])
    error_message = "Node sysctls require dotted Linux sysctl parameter keys and non-empty string values."
  }

  validation {
    condition = alltrue([for node in var.nodes : try(
      alltrue([for name, raw in node.seccomp_profiles :
        can(regex("^[A-Za-z0-9][A-Za-z0-9._-]*\\.json$", name)) && !strcontains(name, "..") &&
        can(keys(jsondecode(raw)))
      ]), false
    )])
    error_message = "Node seccomp_profiles require plain .json profile filenames without path traversal and JSON object bodies."
  }

  validation {
    condition = alltrue([for node in var.nodes : try(
      alltrue([for mod in node.kernel_modules : can(regex("^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$", mod))]) &&
      length(distinct(node.kernel_modules)) == length(node.kernel_modules), false
    )])
    error_message = "Node kernel_modules must be distinct 1-to-64-character Linux kernel module names starting with an ASCII letter or digit."
  }
}

variable "worker_pools" {
  description = "Shared auto-named worker pools mapped to their Kubernetes labels, taints, optional dual-stack node IP subnets, sysctls, seccomp profiles and kernel modules. Omits static HostnameConfig so each instance preserves its provider-assigned hostname."
  type = map(object({
    labels           = optional(map(string), {})
    taints           = optional(map(string), {})
    node_ip_subnets  = optional(list(string), [])
    sysctls          = optional(map(string), {})
    seccomp_profiles = optional(map(string), {})
    kernel_modules   = optional(list(string), [])
  }))
  default  = {}
  nullable = false

  validation {
    condition = alltrue([for name, pool in var.worker_pools : try(
      can(regex("^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$", name)) &&
      alltrue([for key, value in pool.labels :
        can(regex("^([a-z0-9]([-a-z0-9]*[a-z0-9])?(\\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*/)?[A-Za-z0-9]([-A-Za-z0-9_.]*[A-Za-z0-9])?$", key)) &&
        can(regex("^([A-Za-z0-9]([-A-Za-z0-9_.]*[A-Za-z0-9])?)?$", value))
      ]) &&
      alltrue([for key, value in pool.taints :
        can(regex("^([a-z0-9]([-a-z0-9]*[a-z0-9])?(\\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*/)?[A-Za-z0-9]([-A-Za-z0-9_.]*[A-Za-z0-9])?$", key)) &&
        can(regex("^[^:]*:(NoSchedule|PreferNoSchedule|NoExecute)$", value))
      ]) &&
      alltrue([for cidr in pool.node_ip_subnets : can(cidrhost(cidr, 0))]) &&
      length(distinct(pool.node_ip_subnets)) == length(pool.node_ip_subnets) &&
      alltrue([for key, value in pool.sysctls :
        can(regex("^[a-z0-9_]+(\\.[a-z0-9_-]+)+$", key)) && length(trimspace(value)) > 0
      ]) &&
      alltrue([for profile, raw in pool.seccomp_profiles :
        can(regex("^[A-Za-z0-9][A-Za-z0-9._-]*\\.json$", profile)) && !strcontains(profile, "..") &&
        can(keys(jsondecode(raw)))
      ]) &&
      alltrue([for mod in pool.kernel_modules : can(regex("^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$", mod))]) &&
      length(distinct(pool.kernel_modules)) == length(pool.kernel_modules), false
    )])
    error_message = "Worker pools need valid DNS-label names, Kubernetes labels, value:Effect taints, distinct IPv4/IPv6 node_ip_subnets, dotted sysctls, plain .json seccomp profile objects and distinct valid kernel_modules."
  }
}

variable "kubespan_endpoint_filters" {
  description = "IPv4 CIDRs that restrict announced KubeSpan endpoints on every node to the cluster's node subnets."
  type        = list(string)
  default     = []
  nullable    = false

  validation {
    condition     = alltrue([for cidr in var.kubespan_endpoint_filters : can(cidrnetmask(cidr)) && !can(regex(":|(^|[./])0[0-9]", cidr))])
    error_message = "KubeSpan endpoint filters must be positive IPv4 CIDRs without leading zeros."
  }
}

variable "bootstrap" {
  description = "The stable control-plane name, its node IP address and optional forwarded Talos API endpoint IP. Commission once after the caller authenticates that machine and supplies the matching readiness record."
  type = object({
    node         = string
    address      = string
    endpoint     = optional(string)
    commissioned = optional(bool, false)
    ready        = optional(object({ node = string, address = string, endpoint = optional(string) }))
  })
  nullable = false

  validation {
    condition = try(
      var.nodes[var.bootstrap.node].role == "controlplane" &&
      can(cidrhost("${var.bootstrap.address}/${strcontains(var.bootstrap.address, ":") ? 128 : 32}", 0)) &&
      (var.bootstrap.endpoint == null || can(cidrhost("${var.bootstrap.endpoint}/${strcontains(var.bootstrap.endpoint, ":") ? 128 : 32}", 0))) &&
      (var.nodes[var.bootstrap.node].network == null ? true : contains([
        for address in values(var.nodes[var.bootstrap.node].network.addresses) : split("/", address)[0]
      ], var.bootstrap.address)), false
    )
    error_message = "Bootstrap needs a declared control-plane node, its selected Talos IP address and an optional valid IPv4/IPv6 endpoint IP."
  }
}

locals {
  oom_patch = var.cluster.oom == null ? [] : (
    var.cluster.oom.sample_interval != null ||
    var.cluster.oom.trigger_expression != null ||
    var.cluster.oom.cgroup_ranking_expression != null ? [
      merge(
        { kind = "OOMConfig" },
        var.cluster.oom.sample_interval == null ? {} : { sampleInterval = var.cluster.oom.sample_interval },
        var.cluster.oom.trigger_expression == null ? {} : { triggerExpression = var.cluster.oom.trigger_expression },
        var.cluster.oom.cgroup_ranking_expression == null ? {} : { cgroupRankingExpression = var.cluster.oom.cgroup_ranking_expression },
      )
    ] : []
  )

  # Talos v1.14 registers KubeletConfig (not WorkloadResourceConfig) for node memory reservations, eviction and image GC.
  kubelet_config = merge(
    try(var.cluster.kubelet.system_reserved_memory, null) == null ? {} : { systemReserved = { memory = var.cluster.kubelet.system_reserved_memory } },
    try(var.cluster.kubelet.kube_reserved_memory, null) == null ? {} : { kubeReserved = { memory = var.cluster.kubelet.kube_reserved_memory } },
    try(var.cluster.kubelet.eviction_hard_memory, null) == null ? {} : { evictionHard = { "memory.available" = var.cluster.kubelet.eviction_hard_memory } },
    try(var.cluster.kubelet.image_gc_high_percent, null) == null ? {} : { imageGCHighThresholdPercent = var.cluster.kubelet.image_gc_high_percent },
    try(var.cluster.kubelet.image_gc_low_percent, null) == null ? {} : { imageGCLowThresholdPercent = var.cluster.kubelet.image_gc_low_percent },
    try(var.cluster.kubelet.crash_loop_backoff_max, null) == null ? {} : { crashLoopBackOff = { maxContainerRestartPeriod = var.cluster.kubelet.crash_loop_backoff_max } },
  )

  kubelet_patch = length(local.kubelet_config) > 0 ? [
    {
      kind   = "KubeletConfig"
      config = local.kubelet_config
    }
  ] : []

  node_kubelet_patches = {
    for name, node in var.nodes : name => [
      for config in [merge(
        local.kubelet_config,
        try(node.kubelet.system_reserved_memory, null) == null ? {} : { systemReserved = { memory = node.kubelet.system_reserved_memory } },
        try(node.kubelet.kube_reserved_memory, null) == null ? {} : { kubeReserved = { memory = node.kubelet.kube_reserved_memory } },
        try(node.kubelet.eviction_hard_memory, null) == null ? {} : { evictionHard = { "memory.available" = node.kubelet.eviction_hard_memory } },
        )] : {
        kind   = "KubeletConfig"
        config = config
      } if length(config) > 0
    ]
  }

  kubespan_config = merge(
    { kind = "KubeSpanConfig" },
    length(var.kubespan_endpoint_filters) == 0 ? {} : { filters = { endpoints = var.kubespan_endpoint_filters } },
  )

  common_patches = concat(
    [
      {
        kind = "KubePrismConfig"
        port = 7445
      },
      {
        kind     = "DiscoveryServiceConfig"
        name     = "default"
        endpoint = var.cluster.discovery_endpoint
      },
      {
        kind           = "KubeNetworkConfig"
        podSubnets     = [var.cluster.pod_cidrs.ipv4, var.cluster.pod_cidrs.ipv6]
        serviceSubnets = [var.cluster.service_cidrs.ipv4, var.cluster.service_cidrs.ipv6]
      },
      merge(local.kubespan_config, {
        enabled                     = true
        advertiseKubernetesNetworks = true
        allowDownPeerBypass         = false
        mtu                         = 1420
      }),
    ],
    local.oom_patch,
  )

  api_server_extra_args = var.cluster.api_server == null ? {} : merge(
    var.cluster.api_server.max_requests_inflight == null ? {} : { "max-requests-inflight" = tostring(var.cluster.api_server.max_requests_inflight) },
    var.cluster.api_server.max_mutating_requests_inflight == null ? {} : { "max-mutating-requests-inflight" = tostring(var.cluster.api_server.max_mutating_requests_inflight) },
    var.cluster.api_server.event_ttl == null ? {} : { "event-ttl" = var.cluster.api_server.event_ttl },
  )

  api_server_env = var.cluster.api_server == null ? {} : merge(
    var.cluster.api_server.gomemlimit == null ? {} : { GOMEMLIMIT = var.cluster.api_server.gomemlimit },
    var.cluster.api_server.gogc == null ? {} : { GOGC = tostring(var.cluster.api_server.gogc) },
  )

  controller_manager_env = var.cluster.controller_manager == null ? {} : merge(
    var.cluster.controller_manager.gomemlimit == null ? {} : { GOMEMLIMIT = var.cluster.controller_manager.gomemlimit },
    var.cluster.controller_manager.gogc == null ? {} : { GOGC = tostring(var.cluster.controller_manager.gogc) },
  )

  scheduler_env = var.cluster.scheduler == null ? {} : merge(
    var.cluster.scheduler.gomemlimit == null ? {} : { GOMEMLIMIT = var.cluster.scheduler.gomemlimit },
    var.cluster.scheduler.gogc == null ? {} : { GOGC = tostring(var.cluster.scheduler.gogc) },
  )

  # The cluster validation holds the three timings together, so the lease duration stands for them.
  leader_election_args = {
    for component, tuning in { controller_manager = var.cluster.controller_manager, scheduler = var.cluster.scheduler } :
    component => try(tuning.leader_elect_lease_duration, null) == null ? {} : {
      "leader-elect-lease-duration" = tuning.leader_elect_lease_duration
      "leader-elect-renew-deadline" = tuning.leader_elect_renew_deadline
      "leader-elect-retry-period"   = tuning.leader_elect_retry_period
    }
  }

  # Talos v1.14 does not register a standalone EtcdConfig document; etcd flags merge via a v1alpha1 strategic patch.
  etcd_extra_args = var.cluster.etcd == null ? {} : merge(
    var.cluster.etcd.auto_compaction_mode == null ? {} : { "auto-compaction-mode" = var.cluster.etcd.auto_compaction_mode },
    var.cluster.etcd.auto_compaction_retention == null ? {} : { "auto-compaction-retention" = var.cluster.etcd.auto_compaction_retention },
    var.cluster.etcd.quota_backend_bytes == null ? {} : { "quota-backend-bytes" = tostring(var.cluster.etcd.quota_backend_bytes) },
  )

  control_plane_strategic_patches = length(local.etcd_extra_args) > 0 ? [
    {
      cluster = {
        etcd = {
          extraArgs = local.etcd_extra_args
        }
      }
    }
  ] : []

  control_plane_patches = concat(
    [
      { kind = "KubeProxyConfig", enabled = false },
      { kind = "KubeFlannelCNIConfig", "$patch" = "delete" },
      { kind = "KubeCoreDNSConfig", enabled = false },
    ],
    length(local.api_server_extra_args) > 0 || length(local.api_server_env) > 0 || try(var.cluster.api_server.memory_request, null) != null ? [
      merge(
        { kind = "KubeAPIServerConfig" },
        length(local.api_server_extra_args) > 0 ? { extraArgs = local.api_server_extra_args } : {},
        length(local.api_server_env) > 0 ? { env = local.api_server_env } : {},
        # A request only: with a memory limit, Talos appends its own GOMEMLIMIT (95% of the limit) after env.
        try(var.cluster.api_server.memory_request, null) == null ? {} : { resources = { requests = { memory = var.cluster.api_server.memory_request } } },
      )
    ] : [],
    length(local.controller_manager_env) > 0 || length(local.leader_election_args.controller_manager) > 0 ? [
      merge(
        { kind = "KubeControllerManagerConfig" },
        length(local.controller_manager_env) > 0 ? { env = local.controller_manager_env } : {},
        length(local.leader_election_args.controller_manager) > 0 ? { extraArgs = local.leader_election_args.controller_manager } : {},
      )
    ] : [],
    length(local.scheduler_env) > 0 || length(local.leader_election_args.scheduler) > 0 ? [
      merge(
        { kind = "KubeSchedulerConfig" },
        length(local.scheduler_env) > 0 ? { env = local.scheduler_env } : {},
        length(local.leader_election_args.scheduler) > 0 ? { extraArgs = local.leader_election_args.scheduler } : {},
      )
    ] : [],
  )

  node_ip_subnets = {
    for name, node in var.nodes : name => (
      length(node.node_ip_subnets) > 0 ? node.node_ip_subnets : (
        node.network == null ? [] : [
          "${split("/", node.network.addresses.ipv4)[0]}/32",
          "${split("/", node.network.addresses.ipv6)[0]}/128",
        ]
      )
    )
  }

  kube_node_patches = {
    for name, node in var.nodes : name => (
      (node.role == "controlplane" && var.cluster.schedulable_control_plane) ||
      length(node.labels) > 0 || length(node.taints) > 0 || length(local.node_ip_subnets[name]) > 0 ? [
        merge(
          { kind = "KubeNodeConfig" },
          length(node.labels) > 0 ? { labels = node.labels } : {},
          length(node.taints) > 0 ? { taints = node.taints } : (
            node.role == "controlplane" && var.cluster.schedulable_control_plane ? { taints = { "$patch" = "delete" } } : {}
          ),
          length(local.node_ip_subnets[name]) > 0 ? { nodeIP = { validSubnets = local.node_ip_subnets[name] } } : {}
        )
      ] : []
    )
  }

  disk_volume_selectors = {
    for node_name, node in var.nodes : node_name => {
      for vol_name, vol in node.disk_volumes : vol_name => join(" && ", concat(
        ["!system_disk"],
        vol.symlink_suffix != null ? ["disk.symlinks.exists(s, s.endsWith(\"${vol.symlink_suffix}\"))"] : [],
        vol.serial != null ? ["disk.serial == \"${vol.serial}\""] : [],
        vol.wwid != null ? ["disk.wwid == \"${vol.wwid}\""] : [],
        vol.model != null ? ["disk.model == \"${vol.model}\""] : [],
      ))
    }
  }

  machine_patches = {
    for name, node in var.nodes : name => (
      length(node.cert_sans) > 0 || length(node.sysctls) > 0 || length(node.seccomp_profiles) > 0 || length(node.kernel_modules) > 0 ? [
        {
          machine = merge(
            length(node.cert_sans) > 0 ? { certSANs = node.cert_sans } : {},
            length(node.sysctls) > 0 ? { sysctls = node.sysctls } : {},
            length(node.seccomp_profiles) > 0 ? {
              seccompProfiles = [
                for profile_name in sort(keys(node.seccomp_profiles)) : {
                  name  = profile_name
                  value = jsondecode(node.seccomp_profiles[profile_name])
                }
              ]
            } : {},
            length(node.kernel_modules) > 0 ? {
              kernel = {
                modules = [for mod in node.kernel_modules : { name = mod }]
              }
            } : {}
          )
        }
      ] : []
    )
  }

  worker_pool_kube_node_patches = {
    for name, pool in var.worker_pools : name => (
      length(pool.labels) > 0 || length(pool.taints) > 0 || length(pool.node_ip_subnets) > 0 ? [
        merge(
          { kind = "KubeNodeConfig" },
          length(pool.labels) > 0 ? { labels = pool.labels } : {},
          length(pool.taints) > 0 ? { taints = pool.taints } : {},
          length(pool.node_ip_subnets) > 0 ? { nodeIP = { validSubnets = pool.node_ip_subnets } } : {}
        )
      ] : []
    )
  }

  worker_pool_machine_patches = {
    for name, pool in var.worker_pools : name => (
      length(pool.sysctls) > 0 || length(pool.seccomp_profiles) > 0 || length(pool.kernel_modules) > 0 ? [
        {
          machine = merge(
            length(pool.sysctls) > 0 ? { sysctls = pool.sysctls } : {},
            length(pool.seccomp_profiles) > 0 ? {
              seccompProfiles = [
                for profile_name in sort(keys(pool.seccomp_profiles)) : {
                  name  = profile_name
                  value = jsondecode(pool.seccomp_profiles[profile_name])
                }
              ]
            } : {},
            length(pool.kernel_modules) > 0 ? {
              kernel = {
                modules = [for mod in pool.kernel_modules : { name = mod }]
              }
            } : {}
          )
        }
      ] : []
    )
  }
}

resource "talos_machine_secrets" "cluster" {
  talos_version = var.cluster.talos_version

  lifecycle {
    # Creation chooses the secrets format. Later machine versions retain the original CAs and key history.
    ignore_changes = [talos_version]
  }
}

data "talos_machine_configuration" "node" {
  for_each           = var.nodes
  cluster_name       = var.cluster.name
  cluster_endpoint   = var.cluster.endpoint
  machine_type       = each.value.role
  machine_secrets    = talos_machine_secrets.cluster.machine_secrets
  talos_version      = var.cluster.talos_version
  kubernetes_version = var.cluster.kubernetes_version
  docs               = false
  examples           = false
  config_patches = concat(
    [for patch in local.machine_patches[each.key] : yamlencode(patch)],
    [for patch in local.control_plane_strategic_patches : yamlencode(patch) if each.value.role == "controlplane"],
    [
      for patch in concat(
        local.common_patches,
        local.node_kubelet_patches[each.key],
        [{ kind = "HostnameConfig", auto = "off", hostname = each.key }],
        [for patch in local.control_plane_patches : patch if each.value.role == "controlplane"],
        local.kube_node_patches[each.key],
        flatten([for network in each.value.network[*] : concat(
          [
            {
              kind     = "LinkAliasConfig"
              name     = "talos-uplink"
              selector = { match = "link.permanent_addr == b\"${join("", [for octet in split(":", lower(network.mac)) : "\\x${octet}"])}\"" }
            },
            {
              kind      = "LinkConfig"
              name      = "talos-uplink"
              addresses = [for address in values(network.addresses) : { address = address }]
              routes = [for route in network.routes : merge(
                { gateway = route.gateway, metric = 512 },
                route.destination == null ? {} : { destination = route.destination }
              )]
            },
          ],
          length(network.nameservers) > 0 ? [
            {
              kind        = "ResolverConfig"
              nameservers = [for ns in network.nameservers : { address = ns }]
            }
          ] : []
        )]),
        [for name in sort(each.value.directory_volumes) : {
          kind       = "UserVolumeConfig"
          name       = name
          volumeType = "directory"
        }],
        [for name in sort(keys(each.value.disk_volumes)) : {
          kind = "UserVolumeConfig"
          name = name
          provisioning = merge(
            { diskSelector = { match = local.disk_volume_selectors[each.key][name] } },
            each.value.disk_volumes[name].min_size_gib == null ? {} : { minSize = "${each.value.disk_volumes[name].min_size_gib}GiB" },
            each.value.disk_volumes[name].grow ? { grow = true } : {}
          )
          filesystem = {
            type = each.value.disk_volumes[name].filesystem
          }
        }]
      ) : yamlencode(merge({ apiVersion = "v1alpha1" }, patch))
    ]
  )
}

data "talos_machine_configuration" "worker_pool" {
  for_each           = var.worker_pools
  cluster_name       = var.cluster.name
  cluster_endpoint   = var.cluster.endpoint
  machine_type       = "worker"
  machine_secrets    = talos_machine_secrets.cluster.machine_secrets
  talos_version      = var.cluster.talos_version
  kubernetes_version = var.cluster.kubernetes_version
  docs               = false
  examples           = false
  config_patches = concat(
    [for patch in local.worker_pool_machine_patches[each.key] : yamlencode(patch)],
    [
      for patch in concat(
        local.common_patches,
        local.kubelet_patch,
        local.worker_pool_kube_node_patches[each.key],
      ) : yamlencode(merge({ apiVersion = "v1alpha1" }, patch))
    ]
  )
}

resource "talos_machine_bootstrap" "cluster" {
  count                = var.bootstrap.commissioned ? 1 : 0
  node                 = var.bootstrap.address
  endpoint             = coalesce(var.bootstrap.endpoint, var.bootstrap.address)
  client_configuration = talos_machine_secrets.cluster.client_configuration

  lifecycle {
    prevent_destroy = true

    precondition {
      condition = try(
        var.bootstrap.ready.node == var.bootstrap.node &&
        var.bootstrap.ready.address == var.bootstrap.address &&
        (var.bootstrap.endpoint != null && var.bootstrap.endpoint != var.bootstrap.address
          ? var.bootstrap.ready.endpoint == var.bootstrap.endpoint
        : (var.bootstrap.ready.endpoint == null || var.bootstrap.ready.endpoint == var.bootstrap.address)), false
      )
      error_message = "Commissioning requires an authenticated readiness record matching the selected control-plane name, address and explicit forwarded endpoint."
    }
  }
}

resource "talos_cluster_kubeconfig" "cluster" {
  count                = var.bootstrap.commissioned ? 1 : 0
  node                 = talos_machine_bootstrap.cluster[count.index].node
  endpoint             = talos_machine_bootstrap.cluster[count.index].endpoint
  client_configuration = talos_machine_secrets.cluster.client_configuration
}

output "machine_configurations" {
  description = "Raw Talos machine configurations by stable node hostname, for the owning pool's delivery path."
  value       = { for name, configuration in data.talos_machine_configuration.node : name => configuration.machine_configuration }
  sensitive   = true
}

output "worker_pool_machine_configurations" {
  description = "Raw Talos worker machine configurations by shared pool name, preserving automatic per-instance hostnames for autoscaled or Spot pools."
  value       = { for name, configuration in data.talos_machine_configuration.worker_pool : name => configuration.machine_configuration }
  sensitive   = true
}

output "kubespan_endpoint_filter_patch" {
  description = "KubeSpanConfig YAML for a running node, or null for an empty filter list. Compare the live KubeSpanConfig first and apply only when filters.endpoints is absent. Talos merges the patch and appends endpoints, so applying it twice duplicates the entries. Narrowing or removing the list requires a separate operation."
  value       = length(var.kubespan_endpoint_filters) == 0 ? null : yamlencode(merge({ apiVersion = "v1alpha1" }, local.kubespan_config))
}

output "client_configuration" {
  description = "The stack-specific Talos client credentials for the caller's authenticated readiness and operator access."
  value       = talos_machine_secrets.cluster.client_configuration
  sensitive   = true
}

output "kubeconfig" {
  description = "The selected cluster's Kubernetes client configuration, available after bootstrap."
  value       = one(talos_cluster_kubeconfig.cluster[*].kubeconfig_raw)
  sensitive   = true
}
