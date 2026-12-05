mock_provider "talos" {}

variables {
  cluster = {
    name                      = "synthetic"
    endpoint                  = "https://192.0.2.10:6443"
    discovery_endpoint        = "https://192.0.2.2:3000"
    talos_version             = "v1.14.6"
    kubernetes_version        = "1.37.3"
    pod_cidrs                 = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
    service_cidrs             = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
    schedulable_control_plane = true
  }
  nodes = {
    cp-one = {
      role              = "controlplane"
      directory_volumes = ["z-data", "A12345678901234567890123456789012-", "-"]
      network = {
        mac       = "02:00:00:00:00:10"
        addresses = { ipv4 = "192.0.2.10/24", ipv6 = "2001:db8::10/64" }
        routes = [
          { gateway = "192.0.2.1" },
          { destination = "2001:db8:1::/64", gateway = "2001:db8::1" },
        ]
      }
    }
    worker-one = { role = "worker" }
  }
  bootstrap = { node = "cp-one", address = "192.0.2.10" }
}

run "named_nodes" {
  assert {
    condition     = issensitive(output.machine_configurations) && toset(keys(output.machine_configurations)) == toset(["cp-one", "worker-one"])
    error_message = "The sensitive machine configurations must be keyed by the declared stable node names."
  }
  assert {
    condition = (
      data.talos_machine_configuration.node["cp-one"].machine_type == "controlplane" &&
      data.talos_machine_configuration.node["worker-one"].machine_type == "worker" &&
      alltrue([for c in data.talos_machine_configuration.node :
        c.cluster_name == "synthetic" && c.cluster_endpoint == "https://192.0.2.10:6443" &&
        c.talos_version == "v1.14.6" && c.kubernetes_version == "1.37.3" &&
        c.machine_secrets.cluster.id == talos_machine_secrets.cluster.machine_secrets.cluster.id
      ])
    )
    error_message = "Every role config needs the selected endpoint, versions and the stack's single cluster identity."
  }
  assert {
    condition     = length(talos_machine_bootstrap.cluster) == 0 && length(talos_cluster_kubeconfig.cluster) == 0 && output.kubeconfig == null
    error_message = "Cold rendering must not schedule bootstrap or kubeconfig retrieval."
  }
  assert {
    condition = [
      for patch in data.talos_machine_configuration.node["cp-one"].config_patches :
      yamldecode(patch) if yamldecode(patch).kind == "UserVolumeConfig"
      ] == [
      { apiVersion = "v1alpha1", kind = "UserVolumeConfig", name = "-", volumeType = "directory" },
      { apiVersion = "v1alpha1", kind = "UserVolumeConfig", name = "A12345678901234567890123456789012-", volumeType = "directory" },
      { apiVersion = "v1alpha1", kind = "UserVolumeConfig", name = "z-data", volumeType = "directory" },
    ]
    error_message = "A node must receive exactly its requested Talos directory documents in name order."
  }
  assert {
    condition = length([
      for patch in data.talos_machine_configuration.node["worker-one"].config_patches :
      patch if yamldecode(patch).kind == "UserVolumeConfig"
    ]) == 0
    error_message = "A node that omits directory_volumes must receive no directory documents."
  }
  assert {
    condition = alltrue([for c in data.talos_machine_configuration.node :
      [for p in c.config_patches : yamldecode(p) if yamldecode(p).kind == "KubePrismConfig"] == [
        { apiVersion = "v1alpha1", kind = "KubePrismConfig", port = 7445 },
      ]
    ])
    error_message = "Every node role must explicitly configure the local KubePrism port 7445."
  }
  assert {
    condition = alltrue([for c in data.talos_machine_configuration.node :
      one([for p in c.config_patches : yamldecode(p).endpoint if yamldecode(p).kind == "DiscoveryServiceConfig"]) == "https://192.0.2.2:3000" &&
      toset(one([for p in c.config_patches : yamldecode(p).podSubnets if yamldecode(p).kind == "KubeNetworkConfig"])) == toset(["10.40.0.0/16", "fd40::/64"]) &&
      toset(one([for p in c.config_patches : yamldecode(p).serviceSubnets if yamldecode(p).kind == "KubeNetworkConfig"])) == toset(["10.50.0.0/16", "fd50::/112"]) &&
      length([for p in c.config_patches : p if yamldecode(p).kind == "KubeSpanConfig" && yamldecode(p).enabled && yamldecode(p).advertiseKubernetesNetworks && !yamldecode(p).allowDownPeerBypass && yamldecode(p).mtu == 1420]) == 1
    ])
    error_message = "The role configs need explicit discovery, both network families and non-bypassing KubeSpan."
  }
  assert {
    condition = (
      one([for p in data.talos_machine_configuration.node["cp-one"].config_patches : yamldecode(p).hostname if yamldecode(p).kind == "HostnameConfig"]) == "cp-one" &&
      one([for p in data.talos_machine_configuration.node["worker-one"].config_patches : yamldecode(p).hostname if yamldecode(p).kind == "HostnameConfig"]) == "worker-one" &&
      one([for p in data.talos_machine_configuration.node["cp-one"].config_patches : yamldecode(p).selector.match if yamldecode(p).kind == "LinkAliasConfig"]) == "link.permanent_addr == b\"\\x02\\x00\\x00\\x00\\x00\\x10\"" &&
      toset(one([for p in data.talos_machine_configuration.node["cp-one"].config_patches : [for a in yamldecode(p).addresses : a.address] if yamldecode(p).kind == "LinkConfig"])) == toset(["192.0.2.10/24", "2001:db8::10/64"]) &&
      one([for p in data.talos_machine_configuration.node["cp-one"].config_patches : yamldecode(p).routes if yamldecode(p).kind == "LinkConfig"]) == [
        { gateway = "192.0.2.1", metric = 512 },
        { destination = "2001:db8:1::/64", gateway = "2001:db8::1", metric = 512 },
      ] &&
      length([for p in data.talos_machine_configuration.node["cp-one"].config_patches : p if yamldecode(p).kind == "ResolverConfig"]) == 0 &&
      length([for p in data.talos_machine_configuration.node["worker-one"].config_patches : p if contains(["LinkConfig", "LinkAliasConfig", "ResolverConfig"], yamldecode(p).kind)]) == 0
    )
    error_message = "The stable hostname, MAC-bound addresses and metric-512 routes must come from each node's declaration."
  }
  assert {
    condition = (
      toset([for p in data.talos_machine_configuration.node["cp-one"].config_patches : yamldecode(p).kind if try(yamldecode(p)["$patch"], "") == "delete"]) == toset(["KubeFlannelCNIConfig"]) &&
      one([for p in data.talos_machine_configuration.node["cp-one"].config_patches : yamldecode(p) if yamldecode(p).kind == "KubeProxyConfig"]) == {
        apiVersion = "v1alpha1"
        kind       = "KubeProxyConfig"
        enabled    = false
      } &&
      one([for p in data.talos_machine_configuration.node["cp-one"].config_patches : yamldecode(p) if yamldecode(p).kind == "KubeCoreDNSConfig"]) == {
        apiVersion = "v1alpha1"
        kind       = "KubeCoreDNSConfig"
        enabled    = false
      } &&
      one([for p in data.talos_machine_configuration.node["cp-one"].config_patches : yamldecode(p) if yamldecode(p).kind == "KubeNodeConfig"]) == {
        apiVersion = "v1alpha1"
        kind       = "KubeNodeConfig"
        taints     = { "$patch" = "delete" }
        nodeIP     = { validSubnets = ["192.0.2.10/32", "2001:db8::10/128"] }
      } &&
      length([for p in data.talos_machine_configuration.node["cp-one"].config_patches : p if contains(["KubeAPIServerConfig", "KubeControllerManagerConfig", "KubeSchedulerConfig", "OOMConfig", "KubeletConfig"], try(yamldecode(p).kind, "")) || can(yamldecode(p).cluster)]) == 0 &&
      length([for p in data.talos_machine_configuration.node["worker-one"].config_patches : p if contains(["KubeNodeConfig", "KubeAPIServerConfig", "KubeControllerManagerConfig", "KubeSchedulerConfig", "OOMConfig", "KubeletConfig"], try(yamldecode(p).kind, "")) || can(yamldecode(p).cluster)]) == 0
    )
    error_message = "Cilium and Helm CoreDNS assume ownership (flannel removed, kube-proxy and built-in CoreDNS disabled), schedulable control planes drop taints, static links populate exact /32 and /128 KubeNodeConfig validSubnets, and optional tuning patches stay absent when omitted."
  }
}

run "worker_disk_volumes_and_explicit_node_ip_subnets" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        role = "controlplane"
        network = {
          mac       = "02:00:00:00:00:10"
          addresses = { ipv4 = "192.0.2.10/24", ipv6 = "2001:db8::10/64" }
        }
      }
      worker-one = {
        role            = "worker"
        node_ip_subnets = ["198.18.88.0/24", "fd42:350:88::/64"]
        sysctls         = { "user.max_user_namespaces" = "15000" }
        seccomp_profiles = {
          "rootless-build.json" = jsonencode({
            defaultAction = "SCMP_ACT_ERRNO"
            architectures = ["SCMP_ARCH_X86_64", "SCMP_ARCH_AARCH64"]
            syscalls      = [{ names = ["read", "write"], action = "SCMP_ACT_ALLOW" }]
          })
        }
        disk_volumes = {
          longhorn = {
            symlink_suffix = "_incus_data"
            min_size_gib   = 8
            grow           = true
          }
          scratch = {
            serial = "vol0123456789abcdef0"
            model  = "Amazon Elastic Block Store"
          }
        }
      }
    }
  }
  assert {
    condition = [
      for patch in data.talos_machine_configuration.node["worker-one"].config_patches :
      yamldecode(patch) if try(yamldecode(patch).kind, "") == "UserVolumeConfig"
      ] == [
      {
        apiVersion = "v1alpha1"
        kind       = "UserVolumeConfig"
        name       = "longhorn"
        provisioning = {
          diskSelector = { match = "!system_disk && disk.symlinks.exists(s, s.endsWith(\"_incus_data\"))" }
          minSize      = "8GiB"
          grow         = true
        }
        filesystem = { type = "ext4" }
      },
      {
        apiVersion = "v1alpha1"
        kind       = "UserVolumeConfig"
        name       = "scratch"
        provisioning = {
          diskSelector = { match = "!system_disk && disk.serial == \"vol0123456789abcdef0\" && disk.model == \"Amazon Elastic Block Store\"" }
        }
        filesystem = { type = "ext4" }
      },
    ]
    error_message = "A worker disk volume must render a native Talos v1.14 UserVolumeConfig with structurally generated !system_disk CEL from typed disk identity fields."
  }
  assert {
    condition = one([
      for p in data.talos_machine_configuration.node["worker-one"].config_patches :
      yamldecode(p) if try(yamldecode(p).kind, "") == "KubeNodeConfig"
      ]) == {
      apiVersion = "v1alpha1"
      kind       = "KubeNodeConfig"
      nodeIP     = { validSubnets = ["198.18.88.0/24", "fd42:350:88::/64"] }
    }
    error_message = "Explicit node_ip_subnets must render KubeNodeConfig validSubnets for dual-stack node registration."
  }
  assert {
    condition = one([
      for p in data.talos_machine_configuration.node["worker-one"].config_patches :
      yamldecode(p) if can(yamldecode(p).machine)
      ]) == {
      machine = {
        sysctls = { "user.max_user_namespaces" = "15000" }
        seccompProfiles = [
          {
            name = "rootless-build.json"
            value = {
              defaultAction = "SCMP_ACT_ERRNO"
              architectures = ["SCMP_ARCH_X86_64", "SCMP_ARCH_AARCH64"]
              syscalls      = [{ names = ["read", "write"], action = "SCMP_ACT_ALLOW" }]
            }
          }
        ]
      }
    }
    error_message = "Node sysctls and seccomp_profiles must render a v1alpha1 machine patch without apiVersion."
  }
}

run "reject_seccomp_profile_path_traversal" {
  command = plan
  variables {
    nodes = {
      cp-one = { role = "controlplane" }
      worker-one = {
        role             = "worker"
        seccomp_profiles = { "../escape.json" = "{\"defaultAction\":\"SCMP_ACT_ERRNO\"}" }
      }
    }
  }
  expect_failures = [var.nodes]
}

run "reject_non_object_seccomp_profile" {
  command = plan
  variables {
    nodes = {
      cp-one = { role = "controlplane" }
      worker-one = {
        role             = "worker"
        seccomp_profiles = { "bad.json" = "[\"not-an-object\"]" }
      }
    }
  }
  expect_failures = [var.nodes]
}

run "reject_invalid_sysctl_key" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        role    = "controlplane"
        sysctls = { "INVALID KEY" = "1" }
      }
    }
  }
  expect_failures = [var.nodes]
}

run "reject_controlplane_disk_volumes" {
  command = plan
  variables {
    cluster = {
      name                      = "synthetic"
      endpoint                  = "https://192.0.2.10:6443"
      discovery_endpoint        = "https://192.0.2.2:3000"
      talos_version             = "v1.14.6"
      kubernetes_version        = "1.37.3"
      pod_cidrs                 = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs             = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      schedulable_control_plane = false
    }
    nodes = {
      cp-one = {
        role = "controlplane"
        disk_volumes = {
          longhorn = {
            symlink_suffix = "_incus_data"
            min_size_gib   = 8
          }
        }
      }
    }
  }
  expect_failures = [var.nodes]
}

run "schedulable_control_plane_disk_volumes" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        role = "controlplane"
        disk_volumes = {
          longhorn = {
            symlink_suffix = "_incus_data"
            min_size_gib   = 8
          }
        }
        network = {
          mac       = "02:00:00:00:00:10"
          addresses = { ipv4 = "192.0.2.10/24", ipv6 = "2001:db8::10/64" }
        }
      }
    }
  }
  assert {
    condition = (
      [
        for patch in data.talos_machine_configuration.node["cp-one"].config_patches :
        yamldecode(patch) if try(yamldecode(patch).kind, "") == "UserVolumeConfig"
        ] == [
        {
          apiVersion = "v1alpha1"
          kind       = "UserVolumeConfig"
          name       = "longhorn"
          provisioning = {
            diskSelector = { match = "!system_disk && disk.symlinks.exists(s, s.endsWith(\"_incus_data\"))" }
            minSize      = "8GiB"
          }
          filesystem = { type = "ext4" }
        },
      ] &&
      one([
        for patch in data.talos_machine_configuration.node["cp-one"].config_patches :
        yamldecode(patch).taints if try(yamldecode(patch).kind, "") == "KubeNodeConfig"
      ]) == { "$patch" = "delete" }
    )
    error_message = "A schedulable control plane must render UserVolumeConfig disk_volumes while dropping control-plane taints."
  }
}

run "reject_disk_volume_path_name" {
  command = plan
  variables {
    nodes = {
      cp-one = { role = "controlplane" }
      worker-one = {
        role = "worker"
        disk_volumes = {
          "/var/lib/longhorn" = { symlink_suffix = "_incus_data" }
        }
      }
    }
  }
  expect_failures = [var.nodes]
}

run "reject_disk_volume_without_identity" {
  command = plan
  variables {
    nodes = {
      cp-one = { role = "controlplane" }
      worker-one = {
        role = "worker"
        disk_volumes = {
          longhorn = { min_size_gib = 8 }
        }
      }
    }
  }
  expect_failures = [var.nodes]
}

run "reject_disk_volume_cel_injection_in_symlink_suffix" {
  command = plan
  variables {
    nodes = {
      cp-one = { role = "controlplane" }
      worker-one = {
        role = "worker"
        disk_volumes = {
          longhorn = { symlink_suffix = "_incus_data\") || (system_disk" }
        }
      }
    }
  }
  expect_failures = [var.nodes]
}

run "reject_disk_volume_cel_injection_in_serial" {
  command = plan
  variables {
    nodes = {
      cp-one = { role = "controlplane" }
      worker-one = {
        role = "worker"
        disk_volumes = {
          longhorn = { serial = "abc\" || system_disk" }
        }
      }
    }
  }
  expect_failures = [var.nodes]
}

run "reject_disk_volume_cel_injection_in_model" {
  command = plan
  variables {
    nodes = {
      cp-one = { role = "controlplane" }
      worker-one = {
        role = "worker"
        disk_volumes = {
          longhorn = { model = "QEMU\") || true" }
        }
      }
    }
  }
  expect_failures = [var.nodes]
}

run "reject_zero_min_size_gib" {
  command = plan
  variables {
    nodes = {
      cp-one = { role = "controlplane" }
      worker-one = {
        role = "worker"
        disk_volumes = {
          longhorn = {
            symlink_suffix = "_incus_data"
            min_size_gib   = 0
          }
        }
      }
    }
  }
  expect_failures = [var.nodes]
}

run "reject_colliding_directory_and_disk_volume_names" {
  command = plan
  variables {
    nodes = {
      cp-one = { role = "controlplane" }
      worker-one = {
        role              = "worker"
        directory_volumes = ["longhorn"]
        disk_volumes = {
          longhorn = { symlink_suffix = "_incus_data" }
        }
      }
    }
  }
  expect_failures = [var.nodes]
}

run "reject_invalid_disk_volume_filesystem" {
  command = plan
  variables {
    nodes = {
      cp-one = { role = "controlplane" }
      worker-one = {
        role = "worker"
        disk_volumes = {
          longhorn = { symlink_suffix = "_incus_data", filesystem = "ntfs" }
        }
      }
    }
  }
  expect_failures = [var.nodes]
}

run "shared_worker_pools_preserve_automatic_hostnames" {
  command = plan
  variables {
    worker_pools = {
      burst-arm = {
        labels          = { "keroack.xyz/capacity" = "spot", "example.org/use" = "build" }
        taints          = { "keroack.xyz/capacity" = "spot:NoSchedule" }
        node_ip_subnets = ["10.0.0.0/16", "2001:db8:1200::/56"]
        sysctls         = { "user.max_user_namespaces" = "15000" }
        seccomp_profiles = {
          "rootless-build.json" = jsonencode({ defaultAction = "SCMP_ACT_ERRNO" })
        }
      }
    }
  }
  assert {
    condition = (
      issensitive(output.worker_pool_machine_configurations) &&
      toset(keys(output.worker_pool_machine_configurations)) == toset(["burst-arm"]) &&
      data.talos_machine_configuration.worker_pool["burst-arm"].machine_type == "worker" &&
      length([
        for p in data.talos_machine_configuration.worker_pool["burst-arm"].config_patches :
        p if try(yamldecode(p).kind, "") == "HostnameConfig"
      ]) == 0
    )
    error_message = "Shared worker pools must publish sensitive worker configs without a static HostnameConfig override."
  }
  assert {
    condition = one([
      for p in data.talos_machine_configuration.worker_pool["burst-arm"].config_patches :
      yamldecode(p) if try(yamldecode(p).kind, "") == "KubeNodeConfig"
      ]) == {
      apiVersion = "v1alpha1"
      kind       = "KubeNodeConfig"
      labels     = { "keroack.xyz/capacity" = "spot", "example.org/use" = "build" }
      taints     = { "keroack.xyz/capacity" = "spot:NoSchedule" }
      nodeIP     = { validSubnets = ["10.0.0.0/16", "2001:db8:1200::/56"] }
    }
    error_message = "Shared worker pools must render native Talos v1.14 KubeNodeConfig labels, taints and validSubnets."
  }
  assert {
    condition = one([
      for p in data.talos_machine_configuration.worker_pool["burst-arm"].config_patches :
      yamldecode(p) if can(yamldecode(p).machine)
      ]) == {
      machine = {
        sysctls = { "user.max_user_namespaces" = "15000" }
        seccompProfiles = [
          {
            name  = "rootless-build.json"
            value = { defaultAction = "SCMP_ACT_ERRNO" }
          }
        ]
      }
    }
    error_message = "Shared worker pools must render optional sysctls and seccompProfiles via a v1alpha1 machine patch."
  }
}

run "reject_invalid_worker_pool_taint" {
  command = plan
  variables {
    worker_pools = {
      burst-arm = {
        taints = { "keroack.xyz/capacity" = "spot:InvalidEffect" }
      }
    }
  }
  expect_failures = [var.worker_pools]
}

run "reject_invalid_worker_pool_name" {
  command = plan
  variables {
    worker_pools = {
      "BAD_POOL" = {}
    }
  }
  expect_failures = [var.worker_pools]
}

run "reject_invalid_node_ip_subnet" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        role            = "controlplane"
        node_ip_subnets = ["not-a-cidr"]
      }
    }
  }
  expect_failures = [var.nodes]
}

run "directory_names_are_node_local" {
  command = plan
  variables {
    nodes = {
      cp-one     = { role = "controlplane", directory_volumes = ["shared"] }
      worker-one = { role = "worker", directory_volumes = ["shared"] }
    }
  }
  assert {
    condition = alltrue([for config in data.talos_machine_configuration.node :
      [for patch in config.config_patches : yamldecode(patch).name if yamldecode(patch).kind == "UserVolumeConfig"] == ["shared"]
    ])
    error_message = "Different nodes may each request the same directory name."
  }
}

run "reject_duplicate_directory_names" {
  command = plan
  variables {
    nodes = { cp-one = { role = "controlplane", directory_volumes = ["data", "data"] } }
  }
  expect_failures = [var.nodes]
}

run "reject_null_directory_name" {
  command = plan
  variables {
    nodes = { cp-one = { role = "controlplane", directory_volumes = [null] } }
  }
  expect_failures = [var.nodes]
}

run "reject_empty_directory_name" {
  command = plan
  variables {
    nodes = { cp-one = { role = "controlplane", directory_volumes = [""] } }
  }
  expect_failures = [var.nodes]
}

run "reject_long_directory_name" {
  command = plan
  variables {
    nodes = { cp-one = { role = "controlplane", directory_volumes = ["A123456789012345678901234567890123-"] } }
  }
  expect_failures = [var.nodes]
}

run "reject_directory_name_with_underscore" {
  command = plan
  variables {
    nodes = { cp-one = { role = "controlplane", directory_volumes = ["data_dir"] } }
  }
  expect_failures = [var.nodes]
}

run "reject_directory_name_with_non_ascii_letter" {
  command = plan
  variables {
    nodes = { cp-one = { role = "controlplane", directory_volumes = ["dáta"] } }
  }
  expect_failures = [var.nodes]
}

run "new_machine_version_keeps_existing_cas" {
  command = plan
  variables {
    cluster = {
      name                      = "synthetic"
      endpoint                  = "https://192.0.2.10:6443"
      discovery_endpoint        = "https://192.0.2.2:3000"
      talos_version             = "v1.14.7"
      kubernetes_version        = "1.37.3"
      pod_cidrs                 = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs             = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      schedulable_control_plane = true
    }
  }
  assert {
    condition = talos_machine_secrets.cluster.talos_version == "v1.14.6" && alltrue([
      for configuration in data.talos_machine_configuration.node : configuration.talos_version == "v1.14.7"
    ])
    error_message = "New machine configurations take the current Talos contract without recreating the cluster CA."
  }
}

run "requires_both_cidr_families" {
  command = plan
  variables {
    cluster = {
      name                      = "synthetic"
      endpoint                  = "https://192.0.2.10:6443"
      discovery_endpoint        = "https://192.0.2.2:3000"
      talos_version             = "v1.14.6"
      kubernetes_version        = "1.37.3"
      pod_cidrs                 = { ipv4 = "10.40.0.0/16", ipv6 = "10.41.0.0/16" }
      service_cidrs             = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      schedulable_control_plane = true
    }
  }
  expect_failures = [var.cluster]
}

run "commissioning_requires_readiness" {
  command = plan
  variables {
    bootstrap = { node = "cp-one", address = "192.0.2.10", commissioned = true }
  }
  expect_failures = [talos_machine_bootstrap.cluster]
}

run "ready_worker_cannot_bootstrap" {
  command = plan
  variables {
    bootstrap = { node = "worker-one", address = "192.0.2.11" }
  }
  expect_failures = [var.bootstrap]
}

run "readiness_must_name_the_selected_node" {
  command = plan
  variables {
    bootstrap = {
      node  = "cp-one", address = "192.0.2.10", commissioned = true
      ready = { node = "worker-one", address = "192.0.2.10" }
    }
  }
  expect_failures = [talos_machine_bootstrap.cluster]
}

run "readiness_must_match_the_selected_address" {
  command = plan
  variables {
    bootstrap = {
      node  = "cp-one", address = "192.0.2.10", commissioned = true
      ready = { node = "cp-one", address = "192.0.2.11" }
    }
  }
  expect_failures = [talos_machine_bootstrap.cluster]
}

run "commissioned_control_plane" {
  command = plan
  variables {
    bootstrap = {
      node  = "cp-one", address = "192.0.2.10", commissioned = true
      ready = { node = "cp-one", address = "192.0.2.10" }
    }
  }
  assert {
    condition = (
      one(talos_machine_bootstrap.cluster).node == "192.0.2.10" &&
      one(talos_machine_bootstrap.cluster).endpoint == "192.0.2.10" &&
      one(talos_cluster_kubeconfig.cluster).node == "192.0.2.10" &&
      one(talos_cluster_kubeconfig.cluster).endpoint == "192.0.2.10" &&
      one(talos_cluster_kubeconfig.cluster).client_configuration.ca_certificate == talos_machine_secrets.cluster.client_configuration.ca_certificate &&
      issensitive(output.kubeconfig)
    )
    error_message = "Exactly one bootstrap and kubeconfig belong to the authenticated selected control plane."
  }
}

run "commissioned_control_plane_with_forwarded_endpoint" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        role      = "controlplane"
        cert_sans = ["198.51.100.20"]
        network = {
          mac       = "02:00:00:00:00:10"
          addresses = { ipv4 = "192.0.2.10/24", ipv6 = "2001:db8::10/64" }
        }
      }
      worker-one = { role = "worker" }
    }
    bootstrap = {
      node         = "cp-one"
      address      = "192.0.2.10"
      endpoint     = "198.51.100.20"
      commissioned = true
      ready = {
        node     = "cp-one"
        address  = "192.0.2.10"
        endpoint = "198.51.100.20"
      }
    }
  }
  assert {
    condition = (
      one(talos_machine_bootstrap.cluster).node == "192.0.2.10" &&
      one(talos_machine_bootstrap.cluster).endpoint == "198.51.100.20" &&
      one(talos_cluster_kubeconfig.cluster).node == "192.0.2.10" &&
      one(talos_cluster_kubeconfig.cluster).endpoint == "198.51.100.20" &&
      issensitive(output.kubeconfig) &&
      one([
        for p in data.talos_machine_configuration.node["cp-one"].config_patches :
        yamldecode(p) if can(yamldecode(p).machine)
        ]) == {
        machine = {
          certSANs = ["198.51.100.20"]
        }
      } &&
      length([
        for p in data.talos_machine_configuration.node["worker-one"].config_patches :
        p if can(yamldecode(p).machine)
      ]) == 0
    )
    error_message = "A forwarded Talos bootstrap endpoint must keep the control-plane bridge IP as node, target endpoint for API calls and render declared node cert_sans into machine.certSANs."
  }
}

run "node_cert_sans_merge_with_sysctls_and_nameservers_render_resolver_config" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        role      = "controlplane"
        cert_sans = ["198.51.100.20", "api.mgmt.example.internal"]
        sysctls   = { "user.max_user_namespaces" = "15000" }
        network = {
          mac         = "02:00:00:00:00:10"
          addresses   = { ipv4 = "192.0.2.10/24", ipv6 = "2001:db8::10/64" }
          routes      = [{ gateway = "192.0.2.1" }]
          nameservers = ["192.0.2.1", "2001:db8::1"]
        }
      }
    }
    bootstrap = {
      node     = "cp-one"
      address  = "192.0.2.10"
      endpoint = "198.51.100.20"
    }
  }
  assert {
    condition = (
      one([
        for p in data.talos_machine_configuration.node["cp-one"].config_patches :
        yamldecode(p) if can(yamldecode(p).machine)
        ]) == {
        machine = {
          certSANs = ["198.51.100.20", "api.mgmt.example.internal"]
          sysctls  = { "user.max_user_namespaces" = "15000" }
        }
      } &&
      one([
        for p in data.talos_machine_configuration.node["cp-one"].config_patches :
        yamldecode(p) if try(yamldecode(p).kind, "") == "ResolverConfig"
        ]) == {
        apiVersion = "v1alpha1"
        kind       = "ResolverConfig"
        nameservers = [
          { address = "192.0.2.1" },
          { address = "2001:db8::1" },
        ]
      }
    )
    error_message = "Declared node cert_sans must merge with sysctls, and declared network nameservers must render a v1alpha1 ResolverConfig."
  }
}

run "reject_invalid_node_cert_san" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        role      = "controlplane"
        cert_sans = ["https://198.51.100.20:50000"]
      }
    }
  }
  expect_failures = [var.nodes]
}

run "reject_invalid_network_nameserver" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        role = "controlplane"
        network = {
          mac         = "02:00:00:00:00:10"
          addresses   = { ipv4 = "192.0.2.10/24", ipv6 = "2001:db8::10/64" }
          nameservers = ["not-an-ip"]
        }
      }
    }
  }
  expect_failures = [var.nodes]
}

run "reject_invalid_bootstrap_endpoint" {
  command = plan
  variables {
    bootstrap = {
      node     = "cp-one"
      address  = "192.0.2.10"
      endpoint = "not-an-ip"
    }
  }
  expect_failures = [var.bootstrap]
}

run "readiness_must_match_forwarded_endpoint" {
  command = plan
  variables {
    bootstrap = {
      node         = "cp-one"
      address      = "192.0.2.10"
      endpoint     = "198.51.100.20"
      commissioned = true
      ready = {
        node     = "cp-one"
        address  = "192.0.2.10"
        endpoint = "198.51.100.99"
      }
    }
  }
  expect_failures = [talos_machine_bootstrap.cluster]
}

run "readiness_requires_forwarded_endpoint_when_distinct" {
  command = plan
  variables {
    bootstrap = {
      node         = "cp-one"
      address      = "192.0.2.10"
      endpoint     = "198.51.100.20"
      commissioned = true
      ready = {
        node    = "cp-one"
        address = "192.0.2.10"
      }
    }
  }
  expect_failures = [talos_machine_bootstrap.cluster]
}

run "readiness_rejects_empty_forwarded_endpoint" {
  command = plan
  variables {
    bootstrap = {
      node         = "cp-one"
      address      = "192.0.2.10"
      endpoint     = "198.51.100.20"
      commissioned = true
      ready = {
        node     = "cp-one"
        address  = "192.0.2.10"
        endpoint = ""
      }
    }
  }
  expect_failures = [talos_machine_bootstrap.cluster]
}

run "api_server_tuning_applies_only_to_control_plane" {
  command = plan
  variables {
    cluster = {
      name                      = "synthetic"
      endpoint                  = "https://192.0.2.10:6443"
      discovery_endpoint        = "https://192.0.2.2:3000"
      talos_version             = "v1.14.6"
      kubernetes_version        = "1.37.3"
      pod_cidrs                 = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs             = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      schedulable_control_plane = true
      api_server = {
        gomemlimit                     = "1200MiB"
        gogc                           = 50
        max_requests_inflight          = 100
        max_mutating_requests_inflight = 50
      }
    }
    worker_pools = {
      burst-arm = {}
    }
  }
  assert {
    condition = (
      one([
        for p in data.talos_machine_configuration.node["cp-one"].config_patches :
        yamldecode(p) if try(yamldecode(p).kind, "") == "KubeAPIServerConfig"
        ]) == {
        apiVersion = "v1alpha1"
        kind       = "KubeAPIServerConfig"
        extraArgs = {
          "max-requests-inflight"          = "100"
          "max-mutating-requests-inflight" = "50"
        }
        env = {
          GOMEMLIMIT = "1200MiB"
          GOGC       = "50"
        }
      } &&
      length([
        for p in data.talos_machine_configuration.node["worker-one"].config_patches :
        p if try(yamldecode(p).kind, "") == "KubeAPIServerConfig"
      ]) == 0 &&
      length([
        for p in data.talos_machine_configuration.worker_pool["burst-arm"].config_patches :
        p if try(yamldecode(p).kind, "") == "KubeAPIServerConfig"
      ]) == 0
    )
    error_message = "Optional api_server tuning must emit a v1alpha1 KubeAPIServerConfig only on control-plane nodes, never on workers or worker_pools."
  }
}

run "api_server_partial_tuning_omits_empty_sections" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      api_server         = { gomemlimit = "1GiB" }
    }
  }
  assert {
    condition = one([
      for p in data.talos_machine_configuration.node["cp-one"].config_patches :
      yamldecode(p) if try(yamldecode(p).kind, "") == "KubeAPIServerConfig"
      ]) == {
      apiVersion = "v1alpha1"
      kind       = "KubeAPIServerConfig"
      env        = { GOMEMLIMIT = "1GiB" }
    }
    error_message = "Partial api_server tuning must omit empty extraArgs or env keys."
  }
}

run "api_server_memory_request_renders_a_request_and_never_a_limit" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      api_server = {
        gomemlimit     = "1536MiB"
        gogc           = 50
        memory_request = "1536Mi"
      }
    }
    worker_pools = {
      burst-arm = {}
    }
  }
  assert {
    condition = try(one([
      for p in data.talos_machine_configuration.node["cp-one"].config_patches :
      yamldecode(p) if try(yamldecode(p).kind, "") == "KubeAPIServerConfig"
    ]).resources, null) == { requests = { memory = "1536Mi" } }
    error_message = "memory_request must render the control plane's KubeAPIServerConfig resources as a memory request alone, with no limits."
  }
  assert {
    condition = one([
      for p in data.talos_machine_configuration.node["cp-one"].config_patches :
      yamldecode(p).env if try(yamldecode(p).kind, "") == "KubeAPIServerConfig"
    ]) == { GOMEMLIMIT = "1536MiB", GOGC = "50" }
    error_message = "memory_request must leave the API server's GOMEMLIMIT and GOGC exactly as rendered without it."
  }
  assert {
    condition = alltrue([for patches in [
      data.talos_machine_configuration.node["worker-one"].config_patches,
      data.talos_machine_configuration.worker_pool["burst-arm"].config_patches,
      ] : length([for p in patches : p if try(yamldecode(p).kind, "") == "KubeAPIServerConfig" || can(yamldecode(p).resources)]) == 0
    ])
    error_message = "Workers and worker_pools must never receive the API server's memory request."
  }
}

run "api_server_memory_request_alone_emits_the_document" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      api_server         = { memory_request = "1536Mi" }
    }
  }
  assert {
    condition = one([
      for p in data.talos_machine_configuration.node["cp-one"].config_patches :
      yamldecode(p) if try(yamldecode(p).kind, "") == "KubeAPIServerConfig"
      ]) == {
      apiVersion = "v1alpha1"
      kind       = "KubeAPIServerConfig"
      resources  = { requests = { memory = "1536Mi" } }
    }
    error_message = "A memory_request without other api_server settings must still emit a KubeAPIServerConfig holding only that request."
  }
}

run "reject_go_spelling_api_server_memory_request" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      api_server         = { memory_request = "1536MiB" }
    }
  }
  expect_failures = [var.cluster]
}

run "reject_overflow_api_server_memory_request" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      api_server         = { memory_request = "1025Gi" }
    }
  }
  expect_failures = [var.cluster]
}

run "reject_bare_byte_count_api_server_memory_request" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      api_server         = { memory_request = "1536" }
    }
  }
  expect_failures = [var.cluster]
}

run "reject_zero_api_server_memory_request" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      api_server         = { memory_request = "0Mi" }
    }
  }
  expect_failures = [var.cluster]
}

run "reject_overflow_mi_api_server_memory_request" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      api_server         = { memory_request = "1048577Mi" }
    }
  }
  expect_failures = [var.cluster]
}

run "reject_invalid_api_server_gomemlimit" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      api_server         = { gomemlimit = "1200MB" }
    }
  }
  expect_failures = [var.cluster]
}

run "reject_out_of_range_api_server_gogc" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      api_server         = { gogc = 5 }
    }
  }
  expect_failures = [var.cluster]
}

run "reject_non_integer_api_server_gogc" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      api_server         = { gogc = 50.5 }
    }
  }
  expect_failures = [var.cluster]
}

run "reject_zero_api_server_inflight" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      api_server         = { max_requests_inflight = 0 }
    }
  }
  expect_failures = [var.cluster]
}

run "reject_zero_api_server_mutating_inflight" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      api_server         = { max_mutating_requests_inflight = 0 }
    }
  }
  expect_failures = [var.cluster]
}

run "reject_overflow_api_server_gomemlimit" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      api_server         = { gomemlimit = "8589934592GiB" }
    }
  }
  expect_failures = [var.cluster]
}

run "reject_overflow_api_server_inflight" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      api_server         = { max_requests_inflight = 9223372036854775808 }
    }
  }
  expect_failures = [var.cluster]
}

run "reject_overflow_api_server_mutating_inflight" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      api_server         = { max_mutating_requests_inflight = 100001 }
    }
  }
  expect_failures = [var.cluster]
}

run "reject_leading_zero_ipv4_network_nameserver" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        role = "controlplane"
        network = {
          mac         = "02:00:00:00:00:10"
          addresses   = { ipv4 = "192.0.2.10/24", ipv6 = "2001:db8::10/64" }
          nameservers = ["192.000.2.001"]
        }
      }
    }
  }
  expect_failures = [var.nodes]
}

run "reject_leading_zero_ipv4_node_cert_san" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        role      = "controlplane"
        cert_sans = ["192.000.2.001"]
      }
    }
  }
  expect_failures = [var.nodes]
}

run "reject_non_ascii_node_cert_san" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        role = "controlplane"
        # U+0130 (İ) survives cty NFC normalization (unlike U+212A Kelvin sign, which NFC maps to ASCII K)
        # and previously bypassed validation when lower() folded it to ASCII "i".
        cert_sans = ["\u0130ube.example.org"]
      }
    }
  }
  expect_failures = [var.nodes]
}

run "reject_embedded_leading_zero_ipv4_network_nameserver" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        role = "controlplane"
        network = {
          mac         = "02:00:00:00:00:10"
          addresses   = { ipv4 = "192.0.2.10/24", ipv6 = "2001:db8::10/64" }
          nameservers = ["::ffff:192.000.2.001"]
        }
      }
    }
  }
  expect_failures = [var.nodes]
}

run "reject_embedded_leading_zero_ipv4_node_cert_san" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        role      = "controlplane"
        cert_sans = ["::ffff:192.000.2.001"]
      }
    }
  }
  expect_failures = [var.nodes]
}

run "low_memory_control_plane_and_node_tuning" {
  command = plan
  variables {
    cluster = {
      name                      = "synthetic"
      endpoint                  = "https://192.0.2.10:6443"
      discovery_endpoint        = "https://192.0.2.2:3000"
      talos_version             = "v1.14.6"
      kubernetes_version        = "1.37.3"
      pod_cidrs                 = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs             = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      schedulable_control_plane = true
      api_server = {
        gomemlimit                     = "384MiB"
        gogc                           = 40
        max_requests_inflight          = 100
        max_mutating_requests_inflight = 50
        event_ttl                      = "15m"
      }
      controller_manager = {
        gomemlimit = "160MiB"
        gogc       = 40
      }
      scheduler = {
        gomemlimit = "96MiB"
        gogc       = 40
      }
      etcd = {
        auto_compaction_mode      = "periodic"
        auto_compaction_retention = "1h"
        quota_backend_bytes       = 536870912
      }
      oom = {
        sample_interval           = "250ms"
        trigger_expression        = "memory_full_avg10 > 20.0"
        cgroup_ranking_expression = "double(memory_current.orValue(0u))"
      }
      kubelet = {
        system_reserved_memory = "192Mi"
        kube_reserved_memory   = "192Mi"
        eviction_hard_memory   = "128Mi"
        image_gc_high_percent  = 80
        image_gc_low_percent   = 60
      }
    }
    nodes = {
      cp-one = {
        role = "controlplane"
        sysctls = {
          "vm.vfs_cache_pressure"     = "150"
          "vm.dirty_ratio"            = "10"
          "vm.dirty_background_ratio" = "5"
        }
        network = {
          mac       = "02:00:00:00:00:10"
          addresses = { ipv4 = "192.0.2.10/24", ipv6 = "2001:db8::10/64" }
        }
      }
      worker-one = { role = "worker" }
    }
    worker_pools = {
      burst-arm = {}
    }
  }
  assert {
    condition = (
      one([
        for p in data.talos_machine_configuration.node["cp-one"].config_patches :
        yamldecode(p) if try(yamldecode(p).kind, "") == "KubeAPIServerConfig"
        ]) == {
        apiVersion = "v1alpha1"
        kind       = "KubeAPIServerConfig"
        extraArgs = {
          "max-requests-inflight"          = "100"
          "max-mutating-requests-inflight" = "50"
          "event-ttl"                      = "15m"
        }
        env = {
          GOMEMLIMIT = "384MiB"
          GOGC       = "40"
        }
      } &&
      one([
        for p in data.talos_machine_configuration.node["cp-one"].config_patches :
        yamldecode(p) if try(yamldecode(p).kind, "") == "KubeControllerManagerConfig"
        ]) == {
        apiVersion = "v1alpha1"
        kind       = "KubeControllerManagerConfig"
        env = {
          GOMEMLIMIT = "160MiB"
          GOGC       = "40"
        }
      } &&
      one([
        for p in data.talos_machine_configuration.node["cp-one"].config_patches :
        yamldecode(p) if try(yamldecode(p).kind, "") == "KubeSchedulerConfig"
        ]) == {
        apiVersion = "v1alpha1"
        kind       = "KubeSchedulerConfig"
        env = {
          GOMEMLIMIT = "96MiB"
          GOGC       = "40"
        }
      } &&
      one([
        for p in data.talos_machine_configuration.node["cp-one"].config_patches :
        yamldecode(p) if can(yamldecode(p).cluster)
        ]) == {
        cluster = {
          etcd = {
            extraArgs = {
              "auto-compaction-mode"      = "periodic"
              "auto-compaction-retention" = "1h"
              "quota-backend-bytes"       = "536870912"
            }
          }
        }
      }
    )
    error_message = "Control-plane nodes must receive KubeAPIServerConfig (with event-ttl), KubeControllerManagerConfig, KubeSchedulerConfig and cluster.etcd.extraArgs strategic patches."
  }
  assert {
    condition = alltrue([for patches in [
      data.talos_machine_configuration.node["cp-one"].config_patches,
      data.talos_machine_configuration.node["worker-one"].config_patches,
      data.talos_machine_configuration.worker_pool["burst-arm"].config_patches,
      ] : (
      one([for p in patches : yamldecode(p) if try(yamldecode(p).kind, "") == "OOMConfig"]) == {
        apiVersion              = "v1alpha1"
        kind                    = "OOMConfig"
        sampleInterval          = "250ms"
        triggerExpression       = "memory_full_avg10 > 20.0"
        cgroupRankingExpression = "double(memory_current.orValue(0u))"
      } &&
      one([for p in patches : yamldecode(p) if try(yamldecode(p).kind, "") == "KubeletConfig"]) == {
        apiVersion = "v1alpha1"
        kind       = "KubeletConfig"
        config = {
          systemReserved              = { memory = "192Mi" }
          kubeReserved                = { memory = "192Mi" }
          evictionHard                = { "memory.available" = "128Mi" }
          imageGCHighThresholdPercent = 80
          imageGCLowThresholdPercent  = 60
        }
      }
      )
    ])
    error_message = "OOMConfig and KubeletConfig must apply across control planes, named workers and shared worker_pools."
  }
  assert {
    condition = alltrue([for patches in [
      data.talos_machine_configuration.node["worker-one"].config_patches,
      data.talos_machine_configuration.worker_pool["burst-arm"].config_patches,
      ] : length([
        for p in patches :
        p if contains(["KubeAPIServerConfig", "KubeControllerManagerConfig", "KubeSchedulerConfig"], try(yamldecode(p).kind, "")) || can(yamldecode(p).cluster)
      ]) == 0
    ])
    error_message = "Workers and worker_pools must never receive control-plane component or etcd tuning patches."
  }
}

run "partial_low_memory_tuning_omits_empty_sections" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      api_server         = { event_ttl = "30m" }
      controller_manager = { gomemlimit = "160MiB" }
      scheduler          = { gogc = 40 }
      etcd = {
        auto_compaction_mode      = "revision"
        auto_compaction_retention = "1000"
      }
      oom     = { sample_interval = "500ms" }
      kubelet = { eviction_hard_memory = "128Mi" }
    }
  }
  assert {
    condition = (
      one([for p in data.talos_machine_configuration.node["cp-one"].config_patches : yamldecode(p) if try(yamldecode(p).kind, "") == "KubeAPIServerConfig"]) == {
        apiVersion = "v1alpha1"
        kind       = "KubeAPIServerConfig"
        extraArgs  = { "event-ttl" = "30m" }
      } &&
      one([for p in data.talos_machine_configuration.node["cp-one"].config_patches : yamldecode(p) if try(yamldecode(p).kind, "") == "KubeControllerManagerConfig"]) == {
        apiVersion = "v1alpha1"
        kind       = "KubeControllerManagerConfig"
        env        = { GOMEMLIMIT = "160MiB" }
      } &&
      one([for p in data.talos_machine_configuration.node["cp-one"].config_patches : yamldecode(p) if try(yamldecode(p).kind, "") == "KubeSchedulerConfig"]) == {
        apiVersion = "v1alpha1"
        kind       = "KubeSchedulerConfig"
        env        = { GOGC = "40" }
      } &&
      one([for p in data.talos_machine_configuration.node["cp-one"].config_patches : yamldecode(p) if can(yamldecode(p).cluster)]) == {
        cluster = {
          etcd = {
            extraArgs = {
              "auto-compaction-mode"      = "revision"
              "auto-compaction-retention" = "1000"
            }
          }
        }
      } &&
      one([for p in data.talos_machine_configuration.node["worker-one"].config_patches : yamldecode(p) if try(yamldecode(p).kind, "") == "OOMConfig"]) == {
        apiVersion     = "v1alpha1"
        kind           = "OOMConfig"
        sampleInterval = "500ms"
      } &&
      one([for p in data.talos_machine_configuration.node["worker-one"].config_patches : yamldecode(p) if try(yamldecode(p).kind, "") == "KubeletConfig"]) == {
        apiVersion = "v1alpha1"
        kind       = "KubeletConfig"
        config     = { evictionHard = { "memory.available" = "128Mi" } }
      }
    )
    error_message = "Partial tuning blocks must emit only populated keys without empty maps or null fields."
  }
}

run "empty_low_memory_tuning_objects_emit_no_patches" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      api_server         = {}
      controller_manager = {}
      scheduler          = {}
      etcd               = {}
      oom                = {}
      kubelet            = {}
    }
  }
  assert {
    condition = alltrue([for c in data.talos_machine_configuration.node :
      length([
        for p in c.config_patches :
        p if contains(["KubeAPIServerConfig", "KubeControllerManagerConfig", "KubeSchedulerConfig", "OOMConfig", "KubeletConfig"], try(yamldecode(p).kind, "")) || can(yamldecode(p).cluster)
      ]) == 0
    ])
    error_message = "Empty tuning objects must emit no tuning patches."
  }
}

run "leader_election_and_restart_backoff_tuning" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      controller_manager = {
        gomemlimit                  = "384MiB"
        leader_elect_lease_duration = "35s"
        leader_elect_renew_deadline = "25s"
        leader_elect_retry_period   = "3s"
      }
      scheduler = {
        leader_elect_lease_duration = "45s"
        leader_elect_renew_deadline = "30s"
        leader_elect_retry_period   = "3s"
      }
      kubelet = { crash_loop_backoff_max = "45s" }
    }
    worker_pools = { burst-arm = {} }
  }
  assert {
    condition = (
      one([for p in data.talos_machine_configuration.node["cp-one"].config_patches : yamldecode(p) if try(yamldecode(p).kind, "") == "KubeControllerManagerConfig"]) == {
        apiVersion = "v1alpha1"
        kind       = "KubeControllerManagerConfig"
        env        = { GOMEMLIMIT = "384MiB" }
        extraArgs = {
          "leader-elect-lease-duration" = "35s"
          "leader-elect-renew-deadline" = "25s"
          "leader-elect-retry-period"   = "3s"
        }
      } &&
      one([for p in data.talos_machine_configuration.node["cp-one"].config_patches : yamldecode(p) if try(yamldecode(p).kind, "") == "KubeSchedulerConfig"]) == {
        apiVersion = "v1alpha1"
        kind       = "KubeSchedulerConfig"
        extraArgs = {
          "leader-elect-lease-duration" = "45s"
          "leader-elect-renew-deadline" = "30s"
          "leader-elect-retry-period"   = "3s"
        }
      }
    )
    error_message = "Leader election timings must render as the controller manager's and the scheduler's extraArgs, beside their env or alone."
  }
  assert {
    condition = alltrue([for patches in [
      data.talos_machine_configuration.node["cp-one"].config_patches,
      data.talos_machine_configuration.node["worker-one"].config_patches,
      data.talos_machine_configuration.worker_pool["burst-arm"].config_patches,
      ] : one([for p in patches : yamldecode(p) if try(yamldecode(p).kind, "") == "KubeletConfig"]) == {
      apiVersion = "v1alpha1"
      kind       = "KubeletConfig"
      config     = { crashLoopBackOff = { maxContainerRestartPeriod = "45s" } }
    }])
    error_message = "The kubelet's restart back-off cap must render on control planes, named workers and shared worker_pools."
  }
}

run "reject_partial_leader_election" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      controller_manager = { leader_elect_lease_duration = "35s" }
    }
  }
  expect_failures = [var.cluster]
}

run "reject_lease_not_above_renew_deadline" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      scheduler = {
        leader_elect_lease_duration = "30s"
        leader_elect_renew_deadline = "30s"
        leader_elect_retry_period   = "3s"
      }
    }
  }
  expect_failures = [var.cluster]
}

run "reject_renew_deadline_within_jittered_retry" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      controller_manager = {
        leader_elect_lease_duration = "35s"
        leader_elect_renew_deadline = "3s"
        leader_elect_retry_period   = "3s"
      }
    }
  }
  expect_failures = [var.cluster]
}

run "reject_leader_election_without_seconds" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      scheduler = {
        leader_elect_lease_duration = "45"
        leader_elect_renew_deadline = "30s"
        leader_elect_retry_period   = "3s"
      }
    }
  }
  expect_failures = [var.cluster]
}

run "reject_crash_loop_backoff_max_above_300s" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      kubelet            = { crash_loop_backoff_max = "301s" }
    }
  }
  expect_failures = [var.cluster]
}

run "reject_crash_loop_backoff_max_without_seconds" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      kubelet            = { crash_loop_backoff_max = "45" }
    }
  }
  expect_failures = [var.cluster]
}

run "etcd_periodic_retention_without_explicit_mode_and_max_quota" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      etcd = {
        auto_compaction_retention = "1h30m"
        quota_backend_bytes       = 8589934592
      }
    }
  }
  assert {
    condition = one([
      for p in data.talos_machine_configuration.node["cp-one"].config_patches :
      yamldecode(p) if can(yamldecode(p).cluster)
      ]) == {
      cluster = {
        etcd = {
          extraArgs = {
            "auto-compaction-retention" = "1h30m"
            "quota-backend-bytes"       = "8589934592"
          }
        }
      }
    }
    error_message = "Omitted etcd auto_compaction_mode must accept periodic durations and render 8 GiB quota_backend_bytes as an exact integer string."
  }
}

run "reject_zero_api_server_event_ttl" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      api_server         = { event_ttl = "0m" }
    }
  }
  expect_failures = [var.cluster]
}

run "reject_invalid_api_server_event_ttl" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      api_server         = { event_ttl = "not-a-duration" }
    }
  }
  expect_failures = [var.cluster]
}

run "reject_overflow_api_server_event_ttl" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      api_server         = { event_ttl = "10000h" }
    }
  }
  expect_failures = [var.cluster]
}

run "reject_overflow_controller_manager_gomemlimit" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      controller_manager = { gomemlimit = "8589934592GiB" }
    }
  }
  expect_failures = [var.cluster]
}

run "reject_out_of_range_controller_manager_gogc" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      controller_manager = { gogc = 5 }
    }
  }
  expect_failures = [var.cluster]
}

run "reject_invalid_scheduler_gomemlimit" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      scheduler          = { gomemlimit = "96MB" }
    }
  }
  expect_failures = [var.cluster]
}

run "reject_out_of_range_scheduler_gogc" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      scheduler          = { gogc = 501 }
    }
  }
  expect_failures = [var.cluster]
}

run "reject_invalid_etcd_compaction_mode" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      etcd = {
        auto_compaction_mode      = "weekly"
        auto_compaction_retention = "1h"
      }
    }
  }
  expect_failures = [var.cluster]
}

run "reject_etcd_compaction_mode_without_retention" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      etcd = {
        auto_compaction_mode = "periodic"
      }
    }
  }
  expect_failures = [var.cluster]
}

run "reject_etcd_revision_mode_with_duration_retention" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      etcd = {
        auto_compaction_mode      = "revision"
        auto_compaction_retention = "1h"
      }
    }
  }
  expect_failures = [var.cluster]
}

run "reject_etcd_periodic_mode_with_revision_retention" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      etcd = {
        auto_compaction_mode      = "periodic"
        auto_compaction_retention = "1000"
      }
    }
  }
  expect_failures = [var.cluster]
}

run "reject_etcd_quota_below_minimum" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      etcd               = { quota_backend_bytes = 134217727 }
    }
  }
  expect_failures = [var.cluster]
}

run "reject_etcd_quota_above_maximum" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      etcd               = { quota_backend_bytes = 8589934593 }
    }
  }
  expect_failures = [var.cluster]
}

run "reject_non_integer_etcd_quota" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      etcd               = { quota_backend_bytes = 536870912.5 }
    }
  }
  expect_failures = [var.cluster]
}

run "reject_zero_oom_sample_interval" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      oom                = { sample_interval = "0ms" }
    }
  }
  expect_failures = [var.cluster]
}

run "reject_invalid_oom_sample_interval" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      oom                = { sample_interval = "1h" }
    }
  }
  expect_failures = [var.cluster]
}

run "reject_blank_oom_trigger_expression" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      oom                = { trigger_expression = "   " }
    }
  }
  expect_failures = [var.cluster]
}

run "reject_multiline_oom_cgroup_ranking_expression" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      oom                = { cgroup_ranking_expression = "double(memory_current.orValue(0u))\n+ 1.0" }
    }
  }
  expect_failures = [var.cluster]
}

run "reject_invalid_kubelet_memory_suffix" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      kubelet            = { system_reserved_memory = "192MiB" }
    }
  }
  expect_failures = [var.cluster]
}

run "reject_overflow_kubelet_memory" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      kubelet            = { kube_reserved_memory = "2048Gi" }
    }
  }
  expect_failures = [var.cluster]
}

run "reject_kubelet_image_gc_high_without_low" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      kubelet            = { image_gc_high_percent = 70 }
    }
  }
  expect_failures = [var.cluster]
}

run "reject_kubelet_image_gc_low_not_less_than_high" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      kubelet = {
        image_gc_low_percent  = 80
        image_gc_high_percent = 80
      }
    }
  }
  expect_failures = [var.cluster]
}

run "reject_kubelet_image_gc_low_zero" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      kubelet = {
        image_gc_low_percent  = 0
        image_gc_high_percent = 80
      }
    }
  }
  expect_failures = [var.cluster]
}

run "reject_kubelet_image_gc_high_above_100" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      kubelet = {
        image_gc_low_percent  = 60
        image_gc_high_percent = 101
      }
    }
  }
  expect_failures = [var.cluster]
}

run "reject_non_integer_kubelet_image_gc" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      kubelet = {
        image_gc_low_percent  = 60.5
        image_gc_high_percent = 80
      }
    }
  }
  expect_failures = [var.cluster]
}

run "node_and_worker_pool_kernel_modules_merge_into_machine_patches" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        role      = "controlplane"
        cert_sans = ["198.51.100.20"]
        sysctls   = { "user.max_user_namespaces" = "15000" }
        seccomp_profiles = {
          "rootless-build.json" = jsonencode({ defaultAction = "SCMP_ACT_ERRNO" })
        }
        kernel_modules = ["nvidia", "nvidia_uvm", "nvidia_drm", "nvidia_modeset"]
        network = {
          mac       = "02:00:00:00:00:10"
          addresses = { ipv4 = "192.0.2.10/24", ipv6 = "2001:db8::10/64" }
        }
      }
      worker-one = {
        role           = "worker"
        kernel_modules = ["nvidia", "nvidia_uvm"]
      }
    }
    worker_pools = {
      gpu-spot = {
        sysctls        = { "vm.vfs_cache_pressure" = "150" }
        kernel_modules = ["nvidia", "nvidia_uvm", "nvidia_drm", "nvidia_modeset"]
      }
      cpu-spot = {}
    }
  }
  assert {
    condition = (
      one([
        for p in data.talos_machine_configuration.node["cp-one"].config_patches :
        yamldecode(p) if can(yamldecode(p).machine)
        ]) == {
        machine = {
          certSANs = ["198.51.100.20"]
          sysctls  = { "user.max_user_namespaces" = "15000" }
          seccompProfiles = [
            {
              name  = "rootless-build.json"
              value = { defaultAction = "SCMP_ACT_ERRNO" }
            }
          ]
          kernel = {
            modules = [
              { name = "nvidia" },
              { name = "nvidia_uvm" },
              { name = "nvidia_drm" },
              { name = "nvidia_modeset" },
            ]
          }
        }
      } &&
      one([
        for p in data.talos_machine_configuration.node["worker-one"].config_patches :
        yamldecode(p) if can(yamldecode(p).machine)
        ]) == {
        machine = {
          kernel = {
            modules = [
              { name = "nvidia" },
              { name = "nvidia_uvm" },
            ]
          }
        }
      } &&
      one([
        for p in data.talos_machine_configuration.worker_pool["gpu-spot"].config_patches :
        yamldecode(p) if can(yamldecode(p).machine)
        ]) == {
        machine = {
          sysctls = { "vm.vfs_cache_pressure" = "150" }
          kernel = {
            modules = [
              { name = "nvidia" },
              { name = "nvidia_uvm" },
              { name = "nvidia_drm" },
              { name = "nvidia_modeset" },
            ]
          }
        }
      } &&
      length([
        for p in data.talos_machine_configuration.worker_pool["cpu-spot"].config_patches :
        p if can(yamldecode(p).machine)
      ]) == 0
    )
    error_message = "Node and worker_pool kernel_modules must preserve declared order and merge cleanly into v1alpha1 machine patches alongside certSANs, sysctls and seccompProfiles."
  }
}

run "reject_invalid_node_kernel_module_name" {
  command = plan
  variables {
    nodes = {
      cp-one = { role = "controlplane" }
      worker-one = {
        role           = "worker"
        kernel_modules = ["nvidia/bad"]
      }
    }
  }
  expect_failures = [var.nodes]
}

run "reject_duplicate_node_kernel_modules" {
  command = plan
  variables {
    nodes = {
      cp-one = { role = "controlplane" }
      worker-one = {
        role           = "worker"
        kernel_modules = ["nvidia", "nvidia"]
      }
    }
  }
  expect_failures = [var.nodes]
}

run "reject_too_long_node_kernel_module_name" {
  command = plan
  variables {
    nodes = {
      cp-one = { role = "controlplane" }
      worker-one = {
        role           = "worker"
        kernel_modules = ["a1234567890123456789012345678901234567890123456789012345678901234"]
      }
    }
  }
  expect_failures = [var.nodes]
}

run "reject_invalid_worker_pool_kernel_module_name" {
  command = plan
  variables {
    worker_pools = {
      gpu-spot = {
        kernel_modules = ["-nvidia"]
      }
    }
  }
  expect_failures = [var.worker_pools]
}

run "reject_duplicate_worker_pool_kernel_modules" {
  command = plan
  variables {
    worker_pools = {
      gpu-spot = {
        kernel_modules = ["nvidia_uvm", "nvidia_uvm"]
      }
    }
  }
  expect_failures = [var.worker_pools]
}

run "node_kubelet_overrides_merge_without_dropping_cluster_settings" {
  command = plan
  variables {
    cluster = {
      name                      = "synthetic"
      endpoint                  = "https://192.0.2.10:6443"
      discovery_endpoint        = "https://192.0.2.2:3000"
      talos_version             = "v1.14.6"
      kubernetes_version        = "1.37.3"
      pod_cidrs                 = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs             = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      schedulable_control_plane = true
      kubelet = {
        system_reserved_memory = "192Mi"
        kube_reserved_memory   = "192Mi"
        eviction_hard_memory   = "128Mi"
        image_gc_high_percent  = 85
        image_gc_low_percent   = 70
        crash_loop_backoff_max = "45s"
      }
    }
    nodes = {
      cp-one = {
        role = "controlplane"
        kubelet = {
          system_reserved_memory = "704Mi"
          kube_reserved_memory   = "704Mi"
          eviction_hard_memory   = "192Mi"
        }
        network = {
          mac       = "02:00:00:00:00:10"
          addresses = { ipv4 = "192.0.2.10/24", ipv6 = "2001:db8::10/64" }
        }
      }
      worker-gpu = {
        role = "worker"
        kubelet = {
          system_reserved_memory = "672Mi"
          eviction_hard_memory   = "192Mi"
        }
      }
      worker-default = { role = "worker" }
    }
    worker_pools = { burst-arm = {} }
  }
  assert {
    condition = (
      one([for p in data.talos_machine_configuration.node["cp-one"].config_patches : yamldecode(p) if try(yamldecode(p).kind, "") == "KubeletConfig"]) == {
        apiVersion = "v1alpha1"
        kind       = "KubeletConfig"
        config = {
          systemReserved              = { memory = "704Mi" }
          kubeReserved                = { memory = "704Mi" }
          evictionHard                = { "memory.available" = "192Mi" }
          imageGCHighThresholdPercent = 85
          imageGCLowThresholdPercent  = 70
          crashLoopBackOff            = { maxContainerRestartPeriod = "45s" }
        }
      } &&
      one([for p in data.talos_machine_configuration.node["worker-gpu"].config_patches : yamldecode(p) if try(yamldecode(p).kind, "") == "KubeletConfig"]) == {
        apiVersion = "v1alpha1"
        kind       = "KubeletConfig"
        config = {
          systemReserved              = { memory = "672Mi" }
          kubeReserved                = { memory = "192Mi" }
          evictionHard                = { "memory.available" = "192Mi" }
          imageGCHighThresholdPercent = 85
          imageGCLowThresholdPercent  = 70
          crashLoopBackOff            = { maxContainerRestartPeriod = "45s" }
        }
      } &&
      alltrue([for patches in [
        data.talos_machine_configuration.node["worker-default"].config_patches,
        data.talos_machine_configuration.worker_pool["burst-arm"].config_patches,
        ] : one([for p in patches : yamldecode(p) if try(yamldecode(p).kind, "") == "KubeletConfig"]) == {
        apiVersion = "v1alpha1"
        kind       = "KubeletConfig"
        config = {
          systemReserved              = { memory = "192Mi" }
          kubeReserved                = { memory = "192Mi" }
          evictionHard                = { "memory.available" = "128Mi" }
          imageGCHighThresholdPercent = 85
          imageGCLowThresholdPercent  = 70
          crashLoopBackOff            = { maxContainerRestartPeriod = "45s" }
        }
      }])
    )
    error_message = "Per-node kubelet memory reservations must override only the declared keys while preserving cluster-wide kubelet settings such as crashLoopBackOff and image GC thresholds."
  }
}

run "node_kubelet_without_cluster_kubelet" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
    }
    nodes = {
      cp-one = {
        role = "controlplane"
        kubelet = {
          system_reserved_memory = "704Mi"
          kube_reserved_memory   = "704Mi"
          eviction_hard_memory   = "192Mi"
        }
      }
      worker-one   = { role = "worker" }
      worker-empty = { role = "worker", kubelet = {} }
    }
  }
  assert {
    condition = (
      one([for p in data.talos_machine_configuration.node["cp-one"].config_patches : yamldecode(p) if try(yamldecode(p).kind, "") == "KubeletConfig"]) == {
        apiVersion = "v1alpha1"
        kind       = "KubeletConfig"
        config = {
          systemReserved = { memory = "704Mi" }
          kubeReserved   = { memory = "704Mi" }
          evictionHard   = { "memory.available" = "192Mi" }
        }
      } &&
      length([for p in data.talos_machine_configuration.node["worker-one"].config_patches : p if try(yamldecode(p).kind, "") == "KubeletConfig"]) == 0 &&
      length([for p in data.talos_machine_configuration.node["worker-empty"].config_patches : p if try(yamldecode(p).kind, "") == "KubeletConfig"]) == 0
    )
    error_message = "Per-node kubelet overrides must emit a KubeletConfig on that node alone when cluster.kubelet is unset, and empty overrides must emit no patch."
  }
}

run "unchanged_rendering_without_cp_disk_or_node_kubelet" {
  command = plan
  variables {
    cluster = {
      name               = "synthetic"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.3"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
      kubelet = {
        system_reserved_memory = "192Mi"
        kube_reserved_memory   = "192Mi"
        eviction_hard_memory   = "128Mi"
        image_gc_high_percent  = 85
        image_gc_low_percent   = 70
        crash_loop_backoff_max = "45s"
      }
    }
    nodes = {
      cp-one     = { role = "controlplane" }
      worker-one = { role = "worker" }
    }
  }
  assert {
    condition = (
      [for p in data.talos_machine_configuration.node["cp-one"].config_patches : yamldecode(p).kind] == [
        "KubePrismConfig",
        "DiscoveryServiceConfig",
        "KubeNetworkConfig",
        "KubeSpanConfig",
        "KubeletConfig",
        "HostnameConfig",
        "KubeProxyConfig",
        "KubeFlannelCNIConfig",
        "KubeCoreDNSConfig",
      ] &&
      [for p in data.talos_machine_configuration.node["worker-one"].config_patches : yamldecode(p).kind] == [
        "KubePrismConfig",
        "DiscoveryServiceConfig",
        "KubeNetworkConfig",
        "KubeSpanConfig",
        "KubeletConfig",
        "HostnameConfig",
      ]
    )
    error_message = "A cluster that sets neither control-plane disk volumes nor per-node kubelet overrides must render the exact existing patch sequence."
  }
}

run "reject_invalid_node_kubelet_memory_suffix" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        role    = "controlplane"
        kubelet = { system_reserved_memory = "704MiB" }
      }
    }
  }
  expect_failures = [var.nodes]
}

run "reject_overflow_node_kubelet_memory" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        role    = "controlplane"
        kubelet = { kube_reserved_memory = "2048Gi" }
      }
    }
  }
  expect_failures = [var.nodes]
}

run "reject_zero_node_kubelet_eviction_memory" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        role    = "controlplane"
        kubelet = { eviction_hard_memory = "0Mi" }
      }
    }
  }
  expect_failures = [var.nodes]
}
