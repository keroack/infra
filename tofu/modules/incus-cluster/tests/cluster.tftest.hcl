mock_provider "incus" {}

variables {
  remote = "test-host"
  network = {
    name   = "test-c"
    config = { "ipv4.address" = "10.0.0.1/26", "ipv4.nat" = "true" }
  }
  forwards = {
    "192.0.2.1" = {
      description = "API and ingress ports"
      ports       = [{ protocol = "tcp", listen_port = "16443", target_address = "10.0.0.10", target_port = "6443" }]
    }
    "2001:db8::1" = {
      ports = [{ protocol = "tcp", listen_port = "16443", target_address = "fd00::10", target_port = "6443" }]
    }
  }
  volumes = {
    "test-c-worker-1-longhorn" = { pool = "bulk", config = { size = "10GiB" } }
  }
  instances = {
    "test-c-cp-1" = {
      image = "node-image-a"
      config = {
        "limits.memory"               = "1024MiB"
        "user.keroack.kubeadm-config" = "c0nf1g"
        "user.keroack.kubeadm-init"   = "done"
      }
      devices = {
        root = { type = "disk", properties = { path = "/", pool = "fast", size = "20GiB" } }
      }
    }
    "test-c-worker-1" = {
      image  = "node-image-a"
      config = { "limits.memory" = "2048MiB" }
      devices = {
        longhorn = { type = "disk", properties = { pool = "bulk", source = "test-c-worker-1-longhorn" } }
      }
    }
  }
}

run "builds_a_cluster_of_vms_on_its_own_network_at_its_remote" {
  assert {
    condition     = incus_network.cluster[0].type == "bridge" && incus_network.cluster[0].remote == "test-host" && incus_network.cluster[0].config["ipv4.nat"] == "true"
    error_message = "The cluster's network is not Incus's bridge of its inputs on its machine."
  }
  assert {
    condition     = alltrue([for vm in incus_instance.node : vm.type == "virtual-machine" && vm.remote == "test-host" && vm.image == "node-image-a"])
    error_message = "A node is not a VM of its image on the cluster's machine."
  }
  assert {
    condition     = incus_instance.node["test-c-worker-1"].device == toset([{ name = "longhorn", type = "disk", properties = tomap({ pool = "bulk", source = "test-c-worker-1-longhorn" }) }])
    error_message = "A node lacks the devices its inputs give it."
  }
  assert {
    condition     = incus_storage_volume.disk["test-c-worker-1-longhorn"].content_type == "block" && incus_storage_volume.disk["test-c-worker-1-longhorn"].pool == "bulk"
    error_message = "A VM's disk is not a block volume in its pool."
  }
  assert {
    condition     = toset(keys(incus_network_forward.published)) == toset(["192.0.2.1", "2001:db8::1"]) && alltrue([for f in incus_network_forward.published : f.network == "test-c" && f.remote == "test-host"])
    error_message = "The network does not forward on each listen address."
  }
  assert {
    # Incus keeps an absent description as an empty one, which a null would always differ from.
    condition     = incus_network_forward.published["2001:db8::1"].description == "" && alltrue([for p in incus_network_forward.published["192.0.2.1"].ports : p.description == ""])
    error_message = "A forward or a port carries a description Incus would not hold."
  }
}

run "a_rerun_keeps_the_image_a_vm_booted_and_what_its_kubeadm_records_and_takes_the_rest" {
  command = plan

  variables {
    instances = {
      "test-c-cp-1" = {
        image  = "node-image-b"
        config = { "limits.memory" = "2048MiB" }
        devices = {
          root = { type = "disk", properties = { path = "/", pool = "fast", size = "20GiB" } }
        }
      }
      "test-c-worker-1" = {
        image  = "node-image-b"
        config = { "limits.memory" = "2048MiB" }
        devices = {
          longhorn = { type = "disk", properties = { pool = "bulk", source = "test-c-worker-1-longhorn" } }
        }
      }
    }
  }

  assert {
    condition     = alltrue([for vm in incus_instance.node : vm.image == "node-image-a"])
    error_message = "A new image replaces a VM that runs the one it booted."
  }
  assert {
    condition     = lookup(incus_instance.node["test-c-cp-1"].config, "user.keroack.kubeadm-init", "") == "done" && lookup(incus_instance.node["test-c-cp-1"].config, "user.keroack.kubeadm-config", "") == "c0nf1g"
    error_message = "The rerun drops what kubeadm's bootstrap recorded on a control plane."
  }
  assert {
    condition     = incus_instance.node["test-c-cp-1"].config["limits.memory"] == "2048MiB"
    error_message = "The rerun leaves a VM at another size than its inputs give."
  }
}

run "an_ovn_network" {
  command = plan

  variables {
    network = { name = "test-c", type = "ovn" }
  }

  assert {
    condition     = incus_network.cluster[0].type == "ovn" && length(incus_network.cluster[0].config) == 0
    error_message = "The cluster's network is not the type its input names."
  }
}

run "nothing_without_a_cluster" {
  command = plan

  variables {
    network   = null
    forwards  = {}
    volumes   = {}
    instances = {}
  }

  assert {
    condition     = length(incus_network.cluster) + length(incus_network_forward.published) + length(incus_storage_volume.disk) + length(incus_instance.node) == 0
    error_message = "The module builds something no input names."
  }
}
