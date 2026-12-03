mock_provider "hcloud" {
  mock_data "hcloud_images" {
    defaults = { images = [{
      id = 38101, architecture = "arm", type = "snapshot"
      labels = {
        os           = "talos", arch = "arm64", version = "v1.14.6",
        schematic-hi = "11111111111111111111111111111111", schematic-lo = "22222222222222222222222222222222",
      }
      created = "", deprecated = "", deprecation_announced = "", description = "", is_deprecated = false,
      name    = "", os_flavor = "", os_version = "", rapid_deploy = false, unavailable_after = "",
    }] }
  }
  mock_data "hcloud_server_type" {
    defaults = {
      architecture = "arm", locations = [{ name = "fsn1", id = 1, available = true, deprecation_announced = "", is_deprecated = false, recommended = true, unavailable_after = "" }]
    }
  }
  mock_resource "hcloud_firewall" {
    defaults = { id = "38121" }
  }
  mock_resource "hcloud_server" {
    defaults = { id = "38111", ipv4_address = "192.0.2.10", ipv6_address = "2001:db8::10" }
  }
  mock_resource "hcloud_volume" {
    defaults = { id = "38131" }
  }
}

variables {
  pool = {
    name = "workers", scope = "fixture", region = "fsn1", architecture = "arm64", role = "worker", longhorn = true, serving = true
  }
  server_type = "cax11"
  image = {
    snapshot_id = 38101, version = "v1.14.6", architecture = "arm64", platform = "hcloud", profile = "stateful-longhorn"
    schematic   = "1111111111111111111111111111111122222222222222222222222222222222"
  }
  nodes                  = { worker-one = { data_disk = { name = "worker-data", size_gib = 24 } } }
  machine_configurations = { worker-one = "version: v1alpha1\nmachine: {type: worker}\n" }
  prefixes = {
    kubespan_ingress = ["192.0.2.0/24", "2001:db8:1::/64"]
    kubespan_egress  = ["192.0.2.0/24", "2001:db8:1::/64"]
    dns              = ["192.0.2.53/32"]
    ntp              = ["192.0.2.123/32"]
    https            = ["0.0.0.0/0", "::/0"]
    tunnel           = ["203.0.113.64/26", "2001:db8:2::/64"]
  }
}

run "guarded_arm_worker_and_volume" {
  command = apply

  assert {
    condition = try(
      output.nodes["worker-one"].id == 38111 && output.nodes["worker-one"].data_disk_id == 38131, false
    )
    error_message = "The ARM64 worker must expose its project-local server and independent volume identities."
  }
  assert {
    condition = (
      data.hcloud_images.talos.with_selector == "arch=arm64,os=talos,schematic-hi=11111111111111111111111111111111,schematic-lo=22222222222222222222222222222222,version=v1.14.6" &&
      data.hcloud_images.talos.with_architecture == toset(["arm"]) && data.hcloud_images.talos.with_status == toset(["available"]) &&
      !data.hcloud_images.talos.most_recent
    )
    error_message = "The lookup uses both schematic halves, the exact release and architecture, and requires a unique available snapshot."
  }
  assert {
    condition = (
      hcloud_server.node["worker-one"].image == "38101" && hcloud_server.node["worker-one"].server_type == "cax11" &&
      hcloud_server.node["worker-one"].user_data == var.machine_configurations["worker-one"] &&
      hcloud_server.node["worker-one"].location == "fsn1" &&
      hcloud_server.node["worker-one"].firewall_ids == toset([38121]) &&
      output.nodes["worker-one"].ipv4 == "192.0.2.10" && output.nodes["worker-one"].ipv6 == "2001:db8::10"
    )
    error_message = "Use the exact project snapshot, location and raw config, with the firewall selected at server creation."
  }
  assert {
    condition = toset(flatten([
      for rule in hcloud_firewall.pool.rule : [
        for cidr in(rule.direction == "in" ? rule.source_ips : rule.destination_ips) :
        "${rule.direction}/${rule.protocol}/${rule.port}/${cidr}"
      ]
      ])) == toset([
      "in/udp/51820/192.0.2.0/24",
      "in/udp/51820/2001:db8:1::/64",
      "out/udp/51820/192.0.2.0/24",
      "out/udp/51820/2001:db8:1::/64",
      "out/tcp/53/192.0.2.53/32",
      "out/udp/53/192.0.2.53/32",
      "out/udp/123/192.0.2.123/32",
      "out/tcp/443/0.0.0.0/0",
      "out/tcp/443/::/0",
      "out/tcp/7844/203.0.113.64/26",
      "out/udp/7844/203.0.113.64/26",
      "out/tcp/7844/2001:db8:2::/64",
      "out/udp/7844/2001:db8:2::/64",
    ])
    error_message = "Hetzner's provider firewall must contain exactly the approved ingress and egress."
  }
  assert {
    condition = (
      hcloud_volume.data["worker-data"].location == hcloud_server.node["worker-one"].location &&
      hcloud_volume.data["worker-data"].size == 24 && hcloud_volume_attachment.data["worker-one"].server_id == 38111 &&
      hcloud_volume_attachment.data["worker-one"].volume_id == 38131 && !hcloud_volume_attachment.data["worker-one"].automount
    )
    error_message = "Attach the named same-location volume as an independent raw disk."
  }
}

run "routine_image_choice_preserves_applied_server_boot" {
  command = plan
  variables {
    image = {
      snapshot_id = 38102, version = "v1.14.7", architecture = "arm64", platform = "hcloud", profile = "stateful-longhorn"
      schematic   = "3333333333333333333333333333333344444444444444444444444444444444"
    }
    machine_configurations = { worker-one = "version: v1alpha1\nmachine: {type: worker}\n# updated Talos configuration\n" }
  }
  override_data {
    target = data.hcloud_images.talos
    values = { images = [{
      id = 38102, architecture = "arm", type = "snapshot"
      labels = {
        os           = "talos", arch = "arm64", version = "v1.14.7",
        schematic-hi = "33333333333333333333333333333333", schematic-lo = "44444444444444444444444444444444",
      }
      created = "", deprecated = "", deprecation_announced = "", description = "", is_deprecated = false,
      name    = "", os_flavor = "", os_version = "", rapid_deploy = false, unavailable_after = "",
    }] }
  }
  assert {
    condition = (
      hcloud_server.node["worker-one"].image == "38101" &&
      hcloud_server.node["worker-one"].user_data == "version: v1alpha1\nmachine: {type: worker}\n" &&
      output.nodes["worker-one"].id == 38111 && output.nodes["worker-one"].data_disk_id == 38131
    )
    error_message = "A new snapshot and machine config must leave the existing server and named volume intact."
  }
}

run "refuses_ca_qc" {
  command = plan
  variables {
    pool = {
      name = "workers", scope = "fixture", region = "fsn1", architecture = "arm64", role = "worker", longhorn = true, serving = true, require_ca_qc = true
    }
  }
  expect_failures = [var.pool]
}

run "refuses_other_snapshot_with_same_labels" {
  command = plan
  override_data {
    target = data.hcloud_images.talos
    values = { images = [{
      id = 38102, architecture = "arm", type = "snapshot"
      labels = {
        os           = "talos", arch = "arm64", version = "v1.14.6",
        schematic-hi = "11111111111111111111111111111111", schematic-lo = "22222222222222222222222222222222",
      }
      created = "", deprecated = "", deprecation_announced = "", description = "", is_deprecated = false,
      name    = "", os_flavor = "", os_version = "", rapid_deploy = false, unavailable_after = "",
    }] }
  }
  expect_failures = [data.hcloud_images.talos]
}

run "refuses_type_architecture_mismatch" {
  command = plan
  override_data {
    target = data.hcloud_server_type.pool
    values = { architecture = "x86", locations = [{ name = "fsn1", id = 1, available = true, deprecation_announced = "", is_deprecated = false, recommended = true, unavailable_after = "" }] }
  }
  expect_failures = [hcloud_server.node]
}

run "refuses_type_outside_admitted_location" {
  command = plan
  override_data {
    target = data.hcloud_server_type.pool
    values = { architecture = "arm", locations = [{ name = "hil", id = 2, available = true, deprecation_announced = "", is_deprecated = false, recommended = true, unavailable_after = "" }] }
  }
  expect_failures = [hcloud_server.node]
}

run "refuses_fixed_server_architecture_drift" {
  command = plan
  variables {
    pool = {
      name = "workers", scope = "fixture", region = "fsn1", architecture = "amd64", role = "worker", longhorn = true, serving = true
    }
    server_type = "cx22"
    image = {
      snapshot_id = 38103, version = "v1.14.6", architecture = "amd64", platform = "hcloud", profile = "stateful-longhorn"
      schematic   = "5555555555555555555555555555555566666666666666666666666666666666"
    }
  }
  override_data {
    target = data.hcloud_images.talos
    values = { images = [{
      id = 38103, architecture = "x86", type = "snapshot"
      labels = {
        os           = "talos", arch = "amd64", version = "v1.14.6",
        schematic-hi = "55555555555555555555555555555555", schematic-lo = "66666666666666666666666666666666",
      }
      created = "", deprecated = "", deprecation_announced = "", description = "", is_deprecated = false,
      name    = "", os_flavor = "", os_version = "", rapid_deploy = false, unavailable_after = "",
    }] }
  }
  override_data {
    target = data.hcloud_server_type.pool
    values = { architecture = "x86", locations = [{ name = "fsn1", id = 1, available = true, deprecation_announced = "", is_deprecated = false, recommended = true, unavailable_after = "" }] }
  }
  expect_failures = [hcloud_server.node]
}

run "refuses_ambiguous_snapshot_selector" {
  command = plan
  override_data {
    target = data.hcloud_images.talos
    values = { images = [
      for id in [38101, 38102] : {
        id = id, architecture = "arm", type = "snapshot"
        labels = {
          os           = "talos", arch = "arm64", version = "v1.14.6",
          schematic-hi = "11111111111111111111111111111111", schematic-lo = "22222222222222222222222222222222",
        }
        created = "", deprecated = "", deprecation_announced = "", description = "", is_deprecated = false,
        name    = "", os_flavor = "", os_version = "", rapid_deploy = false, unavailable_after = "",
      }
    ] }
  }
  expect_failures = [data.hcloud_images.talos]
}

run "refuses_type_temporarily_unavailable" {
  command = plan
  override_data {
    target = data.hcloud_server_type.pool
    values = { architecture = "arm", locations = [{
      name = "fsn1", id = 1, available = false, deprecation_announced = "", is_deprecated = false, recommended = true, unavailable_after = ""
    }] }
  }
  expect_failures = [hcloud_server.node]
}
