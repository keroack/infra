mock_provider "incus" {
  mock_resource "incus_storage_volume" {
    defaults = { location = "synthetic-storage-member" }
  }
}

variables {
  target  = { remote = "fixture-daemon", project = "fixture-cluster", profile = "fixture-profile", bridge = "fixture-bridge", pool = "fixture-pool" }
  running = true
  nodes = {
    cp-one = {
      image = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
      mac   = "02:00:00:00:00:10", cpus = 2, memory_mib = 2816, root_gib = 10
    }
    worker-one = {
      image     = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
      mac       = "02:00:00:00:00:11", cpus = 2, memory_mib = 2304, root_gib = 10
      data_disk = { name = "worker-one-longhorn", size_gib = 12 }
    }
  }
  machine_configurations = {
    cp-one     = "version: v1alpha1\nmachine: {type: controlplane}\n"
    worker-one = "version: v1alpha1\nmachine: {type: worker}\n"
  }
}

run "named_nodes" {
  assert {
    condition     = lookup(output.node_names, "cp-one", "") == "cp-one"
    error_message = "The module does not preserve the declared stable node names."
  }
  assert {
    condition = (
      toset(keys(incus_instance.node)) == toset(["cp-one", "worker-one"]) &&
      alltrue([for v in incus_instance.node : v.remote == "fixture-daemon" && v.project == "fixture-cluster" && v.profiles == tolist(["fixture-profile"]) && v.type == "virtual-machine" && v.running && !v.ephemeral]) &&
      incus_instance.node["cp-one"].image == "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" &&
      incus_instance.node["worker-one"].image == "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
    )
    error_message = "Each owned VM needs its explicit remote, project, sole profile and exact local birth image."
  }
  assert {
    condition = (
      incus_instance.node["cp-one"].config["limits.cpu"] == "2" &&
      incus_instance.node["cp-one"].config["limits.memory"] == "2816MiB" &&
      incus_instance.node["cp-one"].config["security.guestapi"] == "false" &&
      incus_instance.node["cp-one"].config["security.secureboot"] == "false" &&
      incus_instance.node["cp-one"].config["boot.autostart"] == "false" &&
      incus_instance.node["cp-one"].config["cloud-init.user-data"] == var.machine_configurations["cp-one"] &&
      incus_instance.node["worker-one"].config["cloud-init.user-data"] == var.machine_configurations["worker-one"] &&
      toset([for d in incus_instance.node["cp-one"].device : d.name]) == toset(["root", "eth0", "seed"]) &&
      one([for d in incus_instance.node["cp-one"].device : d if d.name == "root"]) == { name = "root", type = "disk", properties = tomap({ path = "/", pool = "fixture-pool", size = "10GiB" }) } &&
      one([for d in incus_instance.node["cp-one"].device : d if d.name == "eth0"]) == { name = "eth0", type = "nic", properties = tomap({ network = "fixture-bridge", hwaddr = "02:00:00:00:00:10" }) } &&
      one([for d in incus_instance.node["cp-one"].device : d if d.name == "seed"]) == { name = "seed", type = "disk", properties = tomap({ source = "cloud-init:config" }) }
    )
    error_message = "Each VM needs the typed Incus devices and raw node-scoped NoCloud data."
  }
  assert {
    condition = (
      toset(keys(incus_storage_volume.data)) == toset(["worker-one"]) &&
      incus_storage_volume.data["worker-one"].content_type == "block" &&
      incus_storage_volume.data["worker-one"].remote == "fixture-daemon" &&
      incus_storage_volume.data["worker-one"].project == "fixture-cluster" &&
      incus_storage_volume.data["worker-one"].pool == "fixture-pool" &&
      incus_storage_volume.data["worker-one"].config["size"] == "12GiB" &&
      one([for d in incus_instance.node["worker-one"].device : d if d.name == "data"]) == { name = "data", type = "disk", properties = tomap({ pool = "fixture-pool", source = "worker-one-longhorn" }) }
    )
    error_message = "The admitted data consumer gets exactly one separate whole block volume in the same scope."
  }
}

run "stop_cluster_with_storage_attached" {
  variables {
    running = false
  }
  assert {
    condition = (
      alltrue([for v in incus_instance.node : !v.running && !v.ephemeral]) &&
      output.node_names["worker-one"] == "worker-one" &&
      one([for d in incus_instance.node["worker-one"].device : d.properties.source if d.name == "data"]) == "worker-one-longhorn" &&
      incus_storage_volume.data["worker-one"].location == "synthetic-storage-member"
    )
    error_message = "Stopping a pool must retain VM, root and separate storage identities."
  }
}

run "return_cluster_to_service" {
  assert {
    condition     = alltrue([for v in incus_instance.node : v.running && !v.ephemeral]) && output.node_names["cp-one"] == "cp-one" && incus_storage_volume.data["worker-one"].name == "worker-one-longhorn"
    error_message = "A stopped pool must return on the original named VMs and block volume."
  }
}

run "new_birth_image_preserves_existing_vm" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        image = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
        mac   = "02:00:00:00:00:10", cpus = 2, memory_mib = 2816, root_gib = 10
      }
      worker-one = {
        image     = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
        mac       = "02:00:00:00:00:11", cpus = 2, memory_mib = 2304, root_gib = 10
        data_disk = { name = "worker-one-longhorn", size_gib = 12 }
      }
    }
  }
  assert {
    condition     = incus_instance.node["cp-one"].image == "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
    error_message = "Changing the birth image must preserve an existing Talos VM for in-place upgrades."
  }
}

run "refuses_mismatched_node_config" {
  command = plan
  variables {
    machine_configurations = { cp-one = "version: v1alpha1\nmachine: {type: controlplane}\n" }
  }
  expect_failures = [var.machine_configurations]
}

run "refuses_cloud_init_wrappers" {
  command = plan
  variables {
    machine_configurations = {
      cp-one     = "#cloud-config\nusers: []\n"
      worker-one = "version: v1alpha1\nmachine: {type: worker}\n"
    }
  }
  expect_failures = [var.machine_configurations]
}

run "refuses_default_scope" {
  command = plan
  variables {
    target = { remote = "fixture-daemon", project = "default", profile = "default", bridge = "fixture-bridge", pool = "fixture-pool" }
  }
  expect_failures = [var.target]
}

run "refuses_image_alias" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        image = "talos/latest"
        mac   = "02:00:00:00:00:10", cpus = 2, memory_mib = 2816, root_gib = 10
      }
      worker-one = {
        image     = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
        mac       = "02:00:00:00:00:11", cpus = 2, memory_mib = 2304, root_gib = 10
        data_disk = { name = "worker-one-longhorn", size_gib = 12 }
      }
    }
  }
  expect_failures = [var.nodes]
}

run "refuses_duplicate_mac" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        image = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
        mac   = "02:00:00:00:00:10", cpus = 2, memory_mib = 2816, root_gib = 10
      }
      worker-one = {
        image     = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
        mac       = "02:00:00:00:00:10", cpus = 2, memory_mib = 2304, root_gib = 10
        data_disk = { name = "worker-one-longhorn", size_gib = 12 }
      }
    }
  }
  expect_failures = [var.nodes]
}

run "refuses_duplicate_block_volume" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        image     = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
        mac       = "02:00:00:00:00:10", cpus = 2, memory_mib = 2816, root_gib = 10
        data_disk = { name = "worker-one-longhorn", size_gib = 12 }
      }
      worker-one = {
        image     = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
        mac       = "02:00:00:00:00:11", cpus = 2, memory_mib = 2304, root_gib = 10
        data_disk = { name = "worker-one-longhorn", size_gib = 12 }
      }
    }
  }
  expect_failures = [var.nodes]
}

run "data_disk_in_separate_storage_pool" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        image = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
        mac   = "02:00:00:00:00:10", cpus = 2, memory_mib = 2816, root_gib = 10
      }
      worker-one = {
        image     = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
        mac       = "02:00:00:00:00:11", cpus = 2, memory_mib = 2304, root_gib = 10
        data_disk = { name = "worker-one-longhorn", size_gib = 12, pool = "bulk-pool" }
      }
    }
  }
  assert {
    condition = (
      incus_storage_volume.data["worker-one"].pool == "bulk-pool" &&
      one([for d in incus_instance.node["worker-one"].device : d if d.name == "data"]) == { name = "data", type = "disk", properties = tomap({ pool = "bulk-pool", source = "worker-one-longhorn" }) }
    )
    error_message = "A worker data disk must honor an explicit Incus storage pool distinct from the root pool."
  }
}

run "refuses_invalid_data_disk_pool" {
  command = plan
  variables {
    nodes = {
      worker-one = {
        image     = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
        mac       = "02:00:00:00:00:11", cpus = 2, memory_mib = 2304, root_gib = 10
        data_disk = { name = "worker-one-longhorn", size_gib = 12, pool = "bad/pool" }
      }
    }
  }
  expect_failures = [var.nodes]
}

run "static_ips_and_nat_proxies" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        image = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
        mac   = "02:00:00:00:00:10", cpus = 2, memory_mib = 2816, root_gib = 10
        ipv4  = "10.17.0.10"
        ipv6  = "fd4b:6572:6f17::10"
        proxies = {
          api-v4 = { listen = "tcp:10.15.255.254:16447", connect = "tcp:10.17.0.10:6443" }
          api-v6 = { listen = "tcp:[fd4b:6572:6f00::1]:16447", connect = "tcp:[fd4b:6572:6f17::10]:6443" }
        }
      }
      worker-one = {
        image     = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
        mac       = "02:00:00:00:00:11", cpus = 2, memory_mib = 2304, root_gib = 10
        data_disk = { name = "worker-one-longhorn", size_gib = 12 }
      }
    }
  }
  assert {
    condition = (
      one([for d in incus_instance.node["cp-one"].device : d if d.name == "eth0"]) == {
        name       = "eth0"
        type       = "nic"
        properties = tomap({ network = "fixture-bridge", hwaddr = "02:00:00:00:00:10", "ipv4.address" = "10.17.0.10", "ipv6.address" = "fd4b:6572:6f17::10" })
      } &&
      one([for d in incus_instance.node["cp-one"].device : d if d.name == "api-v4"]) == {
        name       = "api-v4"
        type       = "proxy"
        properties = tomap({ listen = "tcp:10.15.255.254:16447", connect = "tcp:10.17.0.10:6443", nat = "true" })
      } &&
      one([for d in incus_instance.node["cp-one"].device : d if d.name == "api-v6"]) == {
        name       = "api-v6"
        type       = "proxy"
        properties = tomap({ listen = "tcp:[fd4b:6572:6f00::1]:16447", connect = "tcp:[fd4b:6572:6f17::10]:6443", nat = "true" })
      } &&
      length([for d in incus_instance.node["worker-one"].device : d if d.type == "proxy"]) == 0 &&
      one([for d in incus_instance.node["worker-one"].device : d if d.name == "eth0"]) == {
        name       = "eth0"
        type       = "nic"
        properties = tomap({ network = "fixture-bridge", hwaddr = "02:00:00:00:00:11" })
      }
    )
    error_message = "Static ipv4/ipv6 must populate eth0 properties and declared proxies must emit nat=true proxy devices without affecting nodes that omit them."
  }
}

run "refuses_invalid_ipv4" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        image = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
        mac   = "02:00:00:00:00:10", cpus = 2, memory_mib = 2816, root_gib = 10
        ipv4  = "192.000.2.001"
      }
      worker-one = {
        image = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
        mac   = "02:00:00:00:00:11", cpus = 2, memory_mib = 2304, root_gib = 10
      }
    }
  }
  expect_failures = [var.nodes]
}

run "refuses_invalid_ipv6" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        image = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
        mac   = "02:00:00:00:00:10", cpus = 2, memory_mib = 2816, root_gib = 10
        ipv6  = "10.17.0.10"
      }
      worker-one = {
        image = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
        mac   = "02:00:00:00:00:11", cpus = 2, memory_mib = 2304, root_gib = 10
      }
    }
  }
  expect_failures = [var.nodes]
}

run "refuses_reserved_proxy_device_name" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        image = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
        mac   = "02:00:00:00:00:10", cpus = 2, memory_mib = 2816, root_gib = 10
        ipv4  = "10.17.0.10"
        proxies = {
          eth0 = { listen = "tcp:10.15.255.254:16447", connect = "tcp:10.17.0.10:6443" }
        }
      }
      worker-one = {
        image = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
        mac   = "02:00:00:00:00:11", cpus = 2, memory_mib = 2304, root_gib = 10
      }
    }
  }
  expect_failures = [var.nodes]
}

run "refuses_non_tcp_proxy" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        image = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
        mac   = "02:00:00:00:00:10", cpus = 2, memory_mib = 2816, root_gib = 10
        ipv4  = "10.17.0.10"
        proxies = {
          kubespan = { listen = "udp:10.15.255.254:51820", connect = "udp:10.17.0.10:51820" }
        }
      }
      worker-one = {
        image = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
        mac   = "02:00:00:00:00:11", cpus = 2, memory_mib = 2304, root_gib = 10
      }
    }
  }
  expect_failures = [var.nodes]
}

run "refuses_proxies_without_static_ip" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        image = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
        mac   = "02:00:00:00:00:10", cpus = 2, memory_mib = 2816, root_gib = 10
        proxies = {
          api-v4 = { listen = "tcp:10.15.255.254:16447", connect = "tcp:10.17.0.10:6443" }
        }
      }
      worker-one = {
        image = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
        mac   = "02:00:00:00:00:11", cpus = 2, memory_mib = 2304, root_gib = 10
      }
    }
  }
  expect_failures = [var.nodes]
}

run "refuses_duplicate_ipv4" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        image = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
        mac   = "02:00:00:00:00:10", cpus = 2, memory_mib = 2816, root_gib = 10
        ipv4  = "10.17.0.10"
      }
      worker-one = {
        image = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
        mac   = "02:00:00:00:00:11", cpus = 2, memory_mib = 2304, root_gib = 10
        ipv4  = "10.17.0.10"
      }
    }
  }
  expect_failures = [var.nodes]
}

run "refuses_duplicate_ipv6" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        image = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
        mac   = "02:00:00:00:00:10", cpus = 2, memory_mib = 2816, root_gib = 10
        ipv6  = "fd4b:6572:6f17::10"
      }
      worker-one = {
        image = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
        mac   = "02:00:00:00:00:11", cpus = 2, memory_mib = 2304, root_gib = 10
        ipv6  = "fd4b:6572:6f17::0010"
      }
    }
  }
  expect_failures = [var.nodes]
}

run "refuses_malformed_proxy_brackets" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        image = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
        mac   = "02:00:00:00:00:10", cpus = 2, memory_mib = 2816, root_gib = 10
        ipv4  = "10.17.0.10"
        proxies = {
          api-v4 = { listen = "tcp:[192.0.2.1:16447", connect = "tcp:10.17.0.10:6443" }
        }
      }
      worker-one = {
        image = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
        mac   = "02:00:00:00:00:11", cpus = 2, memory_mib = 2304, root_gib = 10
      }
    }
  }
  expect_failures = [var.nodes]
}

run "accepts_non_mapped_dotted_ipv6" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        image = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
        mac   = "02:00:00:00:00:10", cpus = 2, memory_mib = 2816, root_gib = 10
        ipv6  = "2001:db8::192.0.2.10"
        proxies = {
          api-v6 = { listen = "tcp:[2001:db8::192.0.2.1]:16447", connect = "tcp:[2001:db8::c000:20a]:6443" }
        }
      }
      worker-one = {
        image = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
        mac   = "02:00:00:00:00:11", cpus = 2, memory_mib = 2304, root_gib = 10
      }
    }
  }
  assert {
    condition = (
      one([for d in incus_instance.node["cp-one"].device : d.properties["ipv6.address"] if d.name == "eth0"]) == "2001:db8::192.0.2.10" &&
      one([for d in incus_instance.node["cp-one"].device : d.properties.listen if d.name == "api-v6"]) == "tcp:[2001:db8::192.0.2.1]:16447"
    )
    error_message = "Valid non-mapped IPv6 addresses with canonical dotted tails must remain accepted."
  }
}

run "refuses_bracketed_ipv4_proxy_endpoint" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        image = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
        mac   = "02:00:00:00:00:10", cpus = 2, memory_mib = 2816, root_gib = 10
        ipv4  = "10.17.0.10"
        proxies = {
          api-v4 = { listen = "tcp:[10.15.255.254]:16447", connect = "tcp:[10.17.0.10]:6443" }
        }
      }
      worker-one = {
        image = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
        mac   = "02:00:00:00:00:11", cpus = 2, memory_mib = 2304, root_gib = 10
      }
    }
  }
  expect_failures = [var.nodes]
}

run "refuses_non_ip_proxy_host" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        image = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
        mac   = "02:00:00:00:00:10", cpus = 2, memory_mib = 2816, root_gib = 10
        ipv4  = "10.17.0.10"
        proxies = {
          api-v4 = { listen = "tcp:example.invalid:16447", connect = "tcp:10.17.0.10:6443" }
        }
      }
      worker-one = {
        image = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
        mac   = "02:00:00:00:00:11", cpus = 2, memory_mib = 2304, root_gib = 10
      }
    }
  }
  expect_failures = [var.nodes]
}

run "refuses_mixed_family_proxy" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        image = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
        mac   = "02:00:00:00:00:10", cpus = 2, memory_mib = 2816, root_gib = 10
        ipv4  = "10.17.0.10"
        ipv6  = "fd4b:6572:6f17::10"
        proxies = {
          api = { listen = "tcp:10.15.255.254:16447", connect = "tcp:[fd4b:6572:6f17::10]:6443" }
        }
      }
      worker-one = {
        image = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
        mac   = "02:00:00:00:00:11", cpus = 2, memory_mib = 2304, root_gib = 10
      }
    }
  }
  expect_failures = [var.nodes]
}

run "refuses_proxy_connect_mismatch_with_node_ip" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        image = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
        mac   = "02:00:00:00:00:10", cpus = 2, memory_mib = 2816, root_gib = 10
        ipv4  = "10.17.0.10"
        proxies = {
          api-v4 = { listen = "tcp:10.15.255.254:16447", connect = "tcp:10.17.0.99:6443" }
        }
      }
      worker-one = {
        image = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
        mac   = "02:00:00:00:00:11", cpus = 2, memory_mib = 2304, root_gib = 10
      }
    }
  }
  expect_failures = [var.nodes]
}

run "refuses_equivalent_ipv6_listener_collision" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        image = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
        mac   = "02:00:00:00:00:10", cpus = 2, memory_mib = 2816, root_gib = 10
        ipv6  = "fd4b:6572:6f17::10"
        proxies = {
          api-v6 = { listen = "tcp:[fd4b:6572:6f00::1]:16447", connect = "tcp:[fd4b:6572:6f17::10]:6443" }
        }
      }
      worker-one = {
        image = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
        mac   = "02:00:00:00:00:11", cpus = 2, memory_mib = 2304, root_gib = 10
        ipv6  = "fd4b:6572:6f17::20"
        proxies = {
          api-v6 = { listen = "tcp:[FD4B:6572:6f00:0:0:0:0:0001]:16447", connect = "tcp:[fd4b:6572:6f17::20]:6443" }
        }
      }
    }
  }
  expect_failures = [var.nodes]
}

run "refuses_wildcard_ipv4_proxy_listen" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        image = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
        mac   = "02:00:00:00:00:10", cpus = 2, memory_mib = 2816, root_gib = 10
        ipv4  = "10.17.0.10"
        proxies = {
          api-v4 = { listen = "tcp:0.0.0.0:16447", connect = "tcp:10.17.0.10:6443" }
        }
      }
      worker-one = {
        image = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
        mac   = "02:00:00:00:00:11", cpus = 2, memory_mib = 2304, root_gib = 10
      }
    }
  }
  expect_failures = [var.nodes]
}

run "refuses_wildcard_ipv6_proxy_listen" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        image = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
        mac   = "02:00:00:00:00:10", cpus = 2, memory_mib = 2816, root_gib = 10
        ipv6  = "fd4b:6572:6f17::10"
        proxies = {
          api-v6 = { listen = "tcp:[::]:16447", connect = "tcp:[fd4b:6572:6f17::10]:6443" }
        }
      }
      worker-one = {
        image = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
        mac   = "02:00:00:00:00:11", cpus = 2, memory_mib = 2304, root_gib = 10
      }
    }
  }
  expect_failures = [var.nodes]
}

run "refuses_ipv4_mapped_ipv6_node_address" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        image = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
        mac   = "02:00:00:00:00:10", cpus = 2, memory_mib = 2816, root_gib = 10
        ipv6  = "::ffff:192.0.2.10"
      }
      worker-one = {
        image = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
        mac   = "02:00:00:00:00:11", cpus = 2, memory_mib = 2304, root_gib = 10
      }
    }
  }
  expect_failures = [var.nodes]
}

run "refuses_ipv4_mapped_ipv6_proxy_endpoint" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        image = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
        mac   = "02:00:00:00:00:10", cpus = 2, memory_mib = 2816, root_gib = 10
        ipv6  = "fd4b:6572:6f17::10"
        proxies = {
          api-v6 = { listen = "tcp:[::ffff:192.0.2.10]:16447", connect = "tcp:[fd4b:6572:6f17::10]:6443" }
        }
      }
      worker-one = {
        image = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
        mac   = "02:00:00:00:00:11", cpus = 2, memory_mib = 2304, root_gib = 10
      }
    }
  }
  expect_failures = [var.nodes]
}

run "node_target_override_and_vfio_gpu_pci_devices" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        image = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
        mac   = "02:00:00:00:00:10", cpus = 2, memory_mib = 2816, root_gib = 10
      }
      worker-one = {
        image     = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
        mac       = "02:00:00:00:00:11", cpus = 4, memory_mib = 6144, root_gib = 20
        target    = { remote = "remote-gpu", project = "gpu-cluster", profile = "gpu-profile", bridge = "gpu-bridge", pool = "gpu-pool" }
        data_disk = { name = "worker-one-models", size_gib = 24 }
        gpu_devices = {
          gpu0 = { gputype = "physical", pci = "0000:01:00.0" }
        }
        pci_devices = {
          "nic0" = { address = "0000:02:00.0" }
        }
      }
    }
  }
  assert {
    condition = (
      incus_instance.node["cp-one"].remote == "fixture-daemon" &&
      incus_instance.node["cp-one"].project == "fixture-cluster" &&
      incus_instance.node["cp-one"].profiles == tolist(["fixture-profile"]) &&
      one([for d in incus_instance.node["cp-one"].device : d.properties.pool if d.name == "root"]) == "fixture-pool" &&
      one([for d in incus_instance.node["cp-one"].device : d.properties.network if d.name == "eth0"]) == "fixture-bridge" &&
      length([for d in incus_instance.node["cp-one"].device : d if contains(["gpu", "pci"], d.type)]) == 0 &&
      incus_instance.node["worker-one"].remote == "remote-gpu" &&
      incus_instance.node["worker-one"].project == "gpu-cluster" &&
      incus_instance.node["worker-one"].profiles == tolist(["gpu-profile"]) &&
      one([for d in incus_instance.node["worker-one"].device : d.properties.pool if d.name == "root"]) == "gpu-pool" &&
      one([for d in incus_instance.node["worker-one"].device : d.properties.network if d.name == "eth0"]) == "gpu-bridge" &&
      incus_storage_volume.data["worker-one"].remote == "remote-gpu" &&
      incus_storage_volume.data["worker-one"].project == "gpu-cluster" &&
      incus_storage_volume.data["worker-one"].pool == "gpu-pool" &&
      one([for d in incus_instance.node["worker-one"].device : d if d.name == "data"]) == {
        name       = "data"
        type       = "disk"
        properties = tomap({ pool = "gpu-pool", source = "worker-one-models" })
      } &&
      one([for d in incus_instance.node["worker-one"].device : d if d.name == "gpu0"]) == {
        name       = "gpu0"
        type       = "gpu"
        properties = tomap({ gputype = "physical", pci = "0000:01:00.0" })
      } &&
      one([for d in incus_instance.node["worker-one"].device : d if d.name == "nic0"]) == {
        name       = "nic0"
        type       = "pci"
        properties = tomap({ address = "0000:02:00.0" })
      }
    )
    error_message = "Per-node target overrides must apply to instance, root, eth0 and data volume while emitting native gpu and pci VFIO devices without affecting default-target nodes."
  }
}

run "same_pci_bdf_allowed_across_different_remotes" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        image = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
        mac   = "02:00:00:00:00:10", cpus = 2, memory_mib = 2816, root_gib = 10
        gpu_devices = {
          gpu0 = { gputype = "physical", pci = "0000:01:00.0" }
        }
      }
      worker-one = {
        image  = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
        mac    = "02:00:00:00:00:11", cpus = 4, memory_mib = 6144, root_gib = 20
        target = { remote = "remote-gpu", project = "gpu-cluster", profile = "gpu-profile", bridge = "gpu-bridge", pool = "gpu-pool" }
        gpu_devices = {
          gpu0 = { gputype = "physical", pci = "0000:01:00.0" }
        }
      }
    }
  }
  assert {
    condition = (
      incus_instance.node["cp-one"].remote == "fixture-daemon" &&
      incus_instance.node["worker-one"].remote == "remote-gpu" &&
      one([for d in incus_instance.node["cp-one"].device : d.properties.pci if d.name == "gpu0"]) == "0000:01:00.0" &&
      one([for d in incus_instance.node["worker-one"].device : d.properties.pci if d.name == "gpu0"]) == "0000:01:00.0"
    )
    error_message = "Identical PCI BDFs on distinct Incus remotes must be permitted."
  }
}

run "refuses_node_target_default_project" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        image = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
        mac   = "02:00:00:00:00:10", cpus = 2, memory_mib = 2816, root_gib = 10
      }
      worker-one = {
        image  = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
        mac    = "02:00:00:00:00:11", cpus = 2, memory_mib = 2304, root_gib = 10
        target = { remote = "remote-gpu", project = "default", profile = "gpu-profile", bridge = "gpu-bridge", pool = "gpu-pool" }
      }
    }
  }
  expect_failures = [var.nodes]
}

run "refuses_node_target_default_profile" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        image = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
        mac   = "02:00:00:00:00:10", cpus = 2, memory_mib = 2816, root_gib = 10
      }
      worker-one = {
        image  = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
        mac    = "02:00:00:00:00:11", cpus = 2, memory_mib = 2304, root_gib = 10
        target = { remote = "remote-gpu", project = "gpu-cluster", profile = "default", bridge = "gpu-bridge", pool = "gpu-pool" }
      }
    }
  }
  expect_failures = [var.nodes]
}

run "refuses_node_target_invalid_remote" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        image = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
        mac   = "02:00:00:00:00:10", cpus = 2, memory_mib = 2816, root_gib = 10
      }
      worker-one = {
        image  = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
        mac    = "02:00:00:00:00:11", cpus = 2, memory_mib = 2304, root_gib = 10
        target = { remote = "bad/remote", project = "gpu-cluster", profile = "gpu-profile", bridge = "gpu-bridge", pool = "gpu-pool" }
      }
    }
  }
  expect_failures = [var.nodes]
}

run "refuses_non_physical_gpu_gputype" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        image = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
        mac   = "02:00:00:00:00:10", cpus = 2, memory_mib = 2816, root_gib = 10
      }
      worker-one = {
        image = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
        mac   = "02:00:00:00:00:11", cpus = 2, memory_mib = 2304, root_gib = 10
        gpu_devices = {
          gpu0 = { gputype = "mig", pci = "0000:01:00.0" }
        }
      }
    }
  }
  expect_failures = [var.nodes]
}

run "refuses_uppercase_gpu_pci_bdf" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        image = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
        mac   = "02:00:00:00:00:10", cpus = 2, memory_mib = 2816, root_gib = 10
      }
      worker-one = {
        image = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
        mac   = "02:00:00:00:00:11", cpus = 2, memory_mib = 2304, root_gib = 10
        gpu_devices = {
          gpu0 = { gputype = "physical", pci = "0000:0A:00.0" }
        }
      }
    }
  }
  expect_failures = [var.nodes]
}

run "refuses_short_pci_device_bdf" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        image = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
        mac   = "02:00:00:00:00:10", cpus = 2, memory_mib = 2816, root_gib = 10
      }
      worker-one = {
        image = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
        mac   = "02:00:00:00:00:11", cpus = 2, memory_mib = 2304, root_gib = 10
        pci_devices = {
          "gpu0-audio" = { address = "01:00.1" }
        }
      }
    }
  }
  expect_failures = [var.nodes]
}

run "refuses_out_of_range_pci_function" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        image = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
        mac   = "02:00:00:00:00:10", cpus = 2, memory_mib = 2816, root_gib = 10
      }
      worker-one = {
        image = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
        mac   = "02:00:00:00:00:11", cpus = 2, memory_mib = 2304, root_gib = 10
        pci_devices = {
          "gpu0-audio" = { address = "0000:01:00.8" }
        }
      }
    }
  }
  expect_failures = [var.nodes]
}

run "refuses_reserved_gpu_device_name" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        image = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
        mac   = "02:00:00:00:00:10", cpus = 2, memory_mib = 2816, root_gib = 10
      }
      worker-one = {
        image = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
        mac   = "02:00:00:00:00:11", cpus = 2, memory_mib = 2304, root_gib = 10
        gpu_devices = {
          root = { gputype = "physical", pci = "0000:01:00.0" }
        }
      }
    }
  }
  expect_failures = [var.nodes]
}

run "refuses_reserved_pci_device_name" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        image = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
        mac   = "02:00:00:00:00:10", cpus = 2, memory_mib = 2816, root_gib = 10
      }
      worker-one = {
        image = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
        mac   = "02:00:00:00:00:11", cpus = 2, memory_mib = 2304, root_gib = 10
        pci_devices = {
          data = { address = "0000:01:00.1" }
        }
      }
    }
  }
  expect_failures = [var.nodes]
}

run "refuses_invalid_gpu_device_name" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        image = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
        mac   = "02:00:00:00:00:10", cpus = 2, memory_mib = 2816, root_gib = 10
      }
      worker-one = {
        image = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
        mac   = "02:00:00:00:00:11", cpus = 2, memory_mib = 2304, root_gib = 10
        gpu_devices = {
          "bad/gpu" = { gputype = "physical", pci = "0000:01:00.0" }
        }
      }
    }
  }
  expect_failures = [var.nodes]
}

run "refuses_device_name_collision_between_gpu_and_pci" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        image = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
        mac   = "02:00:00:00:00:10", cpus = 2, memory_mib = 2816, root_gib = 10
      }
      worker-one = {
        image = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
        mac   = "02:00:00:00:00:11", cpus = 2, memory_mib = 2304, root_gib = 10
        gpu_devices = {
          vfio0 = { gputype = "physical", pci = "0000:01:00.0" }
        }
        pci_devices = {
          vfio0 = { address = "0000:01:00.1" }
        }
      }
    }
  }
  expect_failures = [var.nodes]
}

run "refuses_device_name_collision_between_proxy_and_gpu" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        image = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
        mac   = "02:00:00:00:00:10", cpus = 2, memory_mib = 2816, root_gib = 10
        ipv4  = "10.17.0.10"
        proxies = {
          shared = { listen = "tcp:10.15.255.254:16447", connect = "tcp:10.17.0.10:6443" }
        }
        gpu_devices = {
          shared = { gputype = "physical", pci = "0000:01:00.0" }
        }
      }
      worker-one = {
        image = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
        mac   = "02:00:00:00:00:11", cpus = 2, memory_mib = 2304, root_gib = 10
      }
    }
  }
  expect_failures = [var.nodes]
}

run "refuses_duplicate_pci_bdf_on_same_node" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        image = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
        mac   = "02:00:00:00:00:10", cpus = 2, memory_mib = 2816, root_gib = 10
      }
      worker-one = {
        image = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
        mac   = "02:00:00:00:00:11", cpus = 2, memory_mib = 2304, root_gib = 10
        gpu_devices = {
          gpu0 = { gputype = "physical", pci = "0000:01:00.0" }
        }
        pci_devices = {
          "gpu0-dup" = { address = "0000:01:00.0" }
        }
      }
    }
  }
  expect_failures = [var.nodes]
}

run "refuses_duplicate_pci_bdf_across_nodes_on_same_remote" {
  command = plan
  variables {
    nodes = {
      cp-one = {
        image = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
        mac   = "02:00:00:00:00:10", cpus = 2, memory_mib = 2816, root_gib = 10
        gpu_devices = {
          gpu0 = { gputype = "physical", pci = "0000:01:00.0" }
        }
      }
      worker-one = {
        image  = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
        mac    = "02:00:00:00:00:11", cpus = 2, memory_mib = 2304, root_gib = 10
        target = { remote = "fixture-daemon", project = "other-cluster", profile = "other-profile", bridge = "other-bridge", pool = "other-pool" }
        pci_devices = {
          "gpu0-conflict" = { address = "0000:01:00.0" }
        }
      }
    }
  }
  expect_failures = [var.nodes]
}
