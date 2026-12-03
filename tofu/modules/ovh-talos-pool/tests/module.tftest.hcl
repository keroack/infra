mock_provider "openstack" {
  mock_data "openstack_compute_flavor_v2" {
    defaults = { id = "fixture-flavor" }
  }
  mock_resource "openstack_networking_secgroup_v2" {
    defaults = { id = "15000000-0000-0000-0000-000000000001" }
  }
  mock_resource "openstack_networking_port_v2" {
    defaults = {
      id = "20000000-0000-0000-0000-000000000001", all_fixed_ips = ["192.0.2.10", "2001:db8::10"]
    }
  }
  mock_resource "openstack_compute_instance_v2" {
    defaults = { id = "30000000-0000-0000-0000-000000000001" }
  }
  mock_resource "openstack_blockstorage_volume_v3" {
    defaults = { id = "40000000-0000-0000-0000-000000000001" }
  }
}

override_resource {
  target = openstack_images_image_v2.talos["91cf7687abe4a0da3dc5cab9cd2e47a43dc087527a461102d15a61e275b38354"]
  values = { id = "10000000-0000-0000-0000-000000000001" }
}

override_resource {
  target = openstack_images_image_v2.talos["0e42fd759455c507cc43578de7631df53522e419d4a8df60bbb7fe170c994674"]
  values = { id = "10000000-0000-0000-0000-000000000002" }
}

variables {
  pool = {
    name = "workers", scope = "fixture", region = "BHS5", architecture = "amd64", role = "worker", longhorn = true, require_ca_qc = true, serving = true
  }
  target = {
    flavor_id         = "fixture-flavor"
    availability_zone = "nova"
    network_id        = "90000000-0000-0000-0000-000000000001"
    subnet_ids        = ["91000000-0000-0000-0000-000000000001", "91000000-0000-0000-0000-000000000002"]
    volume_type       = "fixture-volume-type"
  }
  nodes                  = { worker-one = { data_disk = { name = "worker-data", size_gib = 24 } } }
  machine_configurations = { worker-one = "version: v1alpha1\nmachine: {type: worker}\n" }
  selected_image         = "91cf7687abe4a0da3dc5cab9cd2e47a43dc087527a461102d15a61e275b38354"
  images = {
    "91cf7687abe4a0da3dc5cab9cd2e47a43dc087527a461102d15a61e275b38354" = {
      path      = "tests/artifact-a.raw", platform = "openstack", architecture = "amd64", version = "v1.14.6",
      schematic = "1111111111111111111111111111111111111111111111111111111111111111", profile = "stateful-longhorn"
    }
    "0e42fd759455c507cc43578de7631df53522e419d4a8df60bbb7fe170c994674" = {
      path      = "tests/artifact-b.raw", platform = "openstack", architecture = "amd64", version = "v1.14.7",
      schematic = "2222222222222222222222222222222222222222222222222222222222222222", profile = "stateful-longhorn"
    }
  }
  prefixes = {
    kubespan_ingress = ["192.0.2.0/24", "2001:db8:1::/64"]
    kubespan_egress  = ["192.0.2.0/24", "2001:db8:1::/64"]
    dns              = ["192.0.2.53/32"]
    ntp              = ["192.0.2.123/32"]
    https            = ["0.0.0.0/0", "::/0"]
    tunnel           = ["203.0.113.64/26", "2001:db8:2::/64"]
  }
}

run "guarded_nova_node_and_cinder_disk" {
  command = apply

  assert {
    condition = try(
      output.nodes["worker-one"].id == "30000000-0000-0000-0000-000000000001" &&
      output.nodes["worker-one"].port_id == "20000000-0000-0000-0000-000000000001" &&
      output.nodes["worker-one"].data_disk_id == "40000000-0000-0000-0000-000000000001", false
    )
    error_message = "The BHS5 worker must expose its Nova, guarded Neutron port and independent Cinder identities."
  }
  assert {
    condition = alltrue([
      for checksum, image in openstack_images_image_v2.talos :
      image.region == "BHS5" && image.disk_format == "raw" && image.container_format == "bare" &&
      image.visibility == "private" && image.verify_checksum && image.properties.architecture == "x86_64" &&
      image.properties.artifact_sha256 == checksum && image.properties.talos_version == var.images[checksum].version &&
      image.properties.talos_schematic == var.images[checksum].schematic && image.properties.talos_profile == "stateful-longhorn"
    ]) && length(openstack_images_image_v2.talos) == 2
    error_message = "Both raw artifacts must have private regional registrations with their exact provenance."
  }
  assert {
    condition = (
      openstack_networking_secgroup_v2.pool.delete_default_rules && openstack_networking_secgroup_v2.pool.stateful &&
      openstack_networking_port_v2.node["worker-one"].port_security_enabled &&
      openstack_networking_port_v2.node["worker-one"].security_group_ids == toset(["15000000-0000-0000-0000-000000000001"]) &&
      openstack_networking_port_v2.node["worker-one"].network_id == "90000000-0000-0000-0000-000000000001" &&
      toset(openstack_networking_port_v2.node["worker-one"].fixed_ip[*].subnet_id) == toset([
        "91000000-0000-0000-0000-000000000001", "91000000-0000-0000-0000-000000000002"
      ]) && toset(output.nodes["worker-one"].underlay_ips) == toset(["192.0.2.10", "2001:db8::10"])
    )
    error_message = "Neutron must clear default rules and use only the protected port, group and both declared subnets."
  }
  assert {
    condition = alltrue([
      for rule in openstack_networking_secgroup_rule_v2.pool :
      rule.security_group_id == "15000000-0000-0000-0000-000000000001"
      ]) && toset([
      for rule in openstack_networking_secgroup_rule_v2.pool :
      "${rule.direction}/${rule.ethertype}/${rule.protocol}/${rule.port_range_min}-${rule.port_range_max}/${rule.remote_ip_prefix}"
      ]) == toset([
      "ingress/IPv4/udp/51820-51820/192.0.2.0/24",
      "ingress/IPv6/udp/51820-51820/2001:db8:1::/64",
      "egress/IPv4/udp/51820-51820/192.0.2.0/24",
      "egress/IPv6/udp/51820-51820/2001:db8:1::/64",
      "egress/IPv4/tcp/53-53/192.0.2.53/32",
      "egress/IPv4/udp/53-53/192.0.2.53/32",
      "egress/IPv4/udp/123-123/192.0.2.123/32",
      "egress/IPv4/tcp/443-443/0.0.0.0/0",
      "egress/IPv6/tcp/443-443/::/0",
      "egress/IPv4/tcp/7844-7844/203.0.113.64/26",
      "egress/IPv4/udp/7844-7844/203.0.113.64/26",
      "egress/IPv6/tcp/7844-7844/2001:db8:2::/64",
      "egress/IPv6/udp/7844-7844/2001:db8:2::/64",
    ])
    error_message = "Neutron must admit only the selected dual-stack KubeSpan ingress and declared egress."
  }
  assert {
    condition = (
      openstack_compute_instance_v2.node["worker-one"].config_drive &&
      openstack_compute_instance_v2.node["worker-one"].user_data == var.machine_configurations["worker-one"] &&
      openstack_compute_instance_v2.node["worker-one"].image_id == "10000000-0000-0000-0000-000000000001" &&
      openstack_compute_instance_v2.node["worker-one"].flavor_id == "fixture-flavor" &&
      one(openstack_compute_instance_v2.node["worker-one"].network).port == output.nodes["worker-one"].port_id
    )
    error_message = "Nova must boot the exact Glance image with raw config-drive data on the guarded port."
  }
  assert {
    condition = (
      openstack_blockstorage_volume_v3.data["worker-data"].region == "BHS5" &&
      openstack_blockstorage_volume_v3.data["worker-data"].availability_zone == openstack_compute_instance_v2.node["worker-one"].availability_zone &&
      openstack_blockstorage_volume_v3.data["worker-data"].size == 24 &&
      openstack_blockstorage_volume_v3.data["worker-data"].volume_type == "fixture-volume-type" &&
      openstack_compute_volume_attach_v2.data["worker-one"].instance_id == "30000000-0000-0000-0000-000000000001" &&
      openstack_compute_volume_attach_v2.data["worker-one"].volume_id == "40000000-0000-0000-0000-000000000001"
    )
    error_message = "The independent Cinder disk must use the admitted placement and attach to the corresponding Nova VM."
  }
}

run "routine_image_choice_preserves_applied_nova_boot" {
  command = plan
  variables {
    selected_image         = "0e42fd759455c507cc43578de7631df53522e419d4a8df60bbb7fe170c994674"
    machine_configurations = { worker-one = "version: v1alpha1\nmachine: {type: worker}\n# replacement boot config\n" }
  }
  assert {
    condition = (
      length(openstack_images_image_v2.talos) == 2 &&
      openstack_compute_instance_v2.node["worker-one"].image_id == "10000000-0000-0000-0000-000000000001" &&
      openstack_compute_instance_v2.node["worker-one"].user_data == "version: v1alpha1\nmachine: {type: worker}\n" &&
      output.nodes["worker-one"].data_disk_id == "40000000-0000-0000-0000-000000000001"
    )
    error_message = "Changing the birth image and config for new nodes must preserve existing Nova boot inputs and the Cinder disk."
  }
}

run "explicit_glance_birth_replacement_moves_nova" {
  command = plan
  variables {
    selected_image         = "0e42fd759455c507cc43578de7631df53522e419d4a8df60bbb7fe170c994674"
    machine_configurations = { worker-one = "version: v1alpha1\nmachine: {type: worker}\n# replacement boot config\n" }
  }
  plan_options {
    replace = [terraform_data.birth_image["worker-one"]]
  }
  assert {
    condition = (
      openstack_compute_instance_v2.node["worker-one"].image_id == "10000000-0000-0000-0000-000000000002" &&
      output.nodes["worker-one"].data_disk_id == "40000000-0000-0000-0000-000000000001"
    )
    error_message = "Replacing a birth record must replace the corresponding Nova boot while retaining its independent disk."
  }
}

run "refuses_ca_qc_outside_bhs5" {
  command = plan
  variables {
    pool = { name = "workers", scope = "fixture", region = "GRA11", architecture = "amd64", role = "worker", longhorn = true, require_ca_qc = true, serving = true }
  }
  expect_failures = [var.pool]
}

run "refuses_unqualified_bhs5_arm" {
  command = plan
  variables {
    pool = { name = "workers", scope = "fixture", region = "BHS5", architecture = "arm64", role = "worker", longhorn = true, require_ca_qc = true, serving = true }
  }
  expect_failures = [var.pool]
}

run "refuses_unsealed_local_image" {
  command = plan
  variables {
    images = {
      "91cf7687abe4a0da3dc5cab9cd2e47a43dc087527a461102d15a61e275b38354" = {
        path      = "tests/artifact-b.raw", platform = "openstack", architecture = "amd64", version = "v1.14.6",
        schematic = "1111111111111111111111111111111111111111111111111111111111111111", profile = "stateful-longhorn"
      }
    }
  }
  expect_failures = [var.images]
}

run "refuses_wrong_flavor_id" {
  command = plan
  override_data {
    target = data.openstack_compute_flavor_v2.pool
    values = { id = "elsewhere" }
  }
  expect_failures = [openstack_compute_instance_v2.node]
}

run "fixed_gateway_has_only_the_declared_listener" {
  command = plan
  variables {
    pool                   = { name = "gateway", scope = "fixture", region = "BHS5", architecture = "amd64", role = "controlplane", gateway = true }
    nodes                  = { gateway-one = {} }
    machine_configurations = { gateway-one = "version: v1alpha1\nmachine: {type: controlplane}\n" }
    images = {
      "91cf7687abe4a0da3dc5cab9cd2e47a43dc087527a461102d15a61e275b38354" = {
        path      = "tests/artifact-a.raw", platform = "openstack", architecture = "amd64", version = "v1.14.6",
        schematic = "3333333333333333333333333333333333333333333333333333333333333333", profile = "cp-gateway"
      }
    }
    prefixes = {
      kubespan_ingress = ["192.0.2.0/24", "2001:db8:1::/64"]
      gateway_ingress  = ["198.51.100.4/32"]
      kubespan_egress  = ["192.0.2.0/24", "2001:db8:1::/64"]
      dns              = ["192.0.2.53/32"]
      ntp              = ["192.0.2.123/32"]
      https            = ["0.0.0.0/0", "::/0"]
    }
  }

  assert {
    condition = length(openstack_blockstorage_volume_v3.data) == 0 && toset([
      for rule in openstack_networking_secgroup_rule_v2.pool :
      "${rule.protocol}/${rule.port_range_min}-${rule.port_range_max}/${rule.remote_ip_prefix}" if rule.direction == "ingress"
      ]) == toset([
      "udp/51820-51820/192.0.2.0/24",
      "udp/51820-51820/2001:db8:1::/64",
      "udp/41641-41641/198.51.100.4/32",
    ])
    error_message = "The stable gateway adds only its declared UDP listener and carries no Longhorn disk."
  }
}

run "refuses_omitted_glance_birth_image" {
  command = plan
  variables {
    selected_image = "0e42fd759455c507cc43578de7631df53522e419d4a8df60bbb7fe170c994674"
    images = {
      "0e42fd759455c507cc43578de7631df53522e419d4a8df60bbb7fe170c994674" = {
        path      = "tests/artifact-b.raw", platform = "openstack", architecture = "amd64", version = "v1.14.7",
        schematic = "2222222222222222222222222222222222222222222222222222222222222222", profile = "stateful-longhorn"
      }
    }
  }
  expect_failures = [openstack_compute_instance_v2.node]
}

run "restoring_registered_glance_birth_image_compensates" {
  command = plan
  assert {
    condition = (
      length(openstack_images_image_v2.talos) == 2 &&
      openstack_compute_instance_v2.node["worker-one"].image_id == "10000000-0000-0000-0000-000000000001"
    )
    error_message = "Restoring the used catalog entry must retain the existing node and its birth image."
  }
}

run "retire_nova_node_before_retiring_birth_image" {
  command = apply
  variables {
    selected_image         = "0e42fd759455c507cc43578de7631df53522e419d4a8df60bbb7fe170c994674"
    nodes                  = { worker-two = { data_disk = { name = "worker-data", size_gib = 24 } } }
    machine_configurations = { worker-two = "version: v1alpha1\nmachine: {type: worker}\n" }
  }
  assert {
    condition = (
      length(openstack_images_image_v2.talos) == 2 && keys(openstack_compute_instance_v2.node) == ["worker-two"] &&
      openstack_compute_instance_v2.node["worker-two"].image_id == "10000000-0000-0000-0000-000000000002" &&
      output.nodes["worker-two"].data_disk_id == "40000000-0000-0000-0000-000000000001"
    )
    error_message = "Retire the old Nova node while retaining both image registrations and the independent Cinder disk."
  }
}

run "can_retire_glance_image_after_last_node" {
  command = plan
  variables {
    selected_image         = "0e42fd759455c507cc43578de7631df53522e419d4a8df60bbb7fe170c994674"
    nodes                  = { worker-two = { data_disk = { name = "worker-data", size_gib = 24 } } }
    machine_configurations = { worker-two = "version: v1alpha1\nmachine: {type: worker}\n" }
    images = {
      "0e42fd759455c507cc43578de7631df53522e419d4a8df60bbb7fe170c994674" = {
        path      = "tests/artifact-b.raw", platform = "openstack", architecture = "amd64", version = "v1.14.7",
        schematic = "2222222222222222222222222222222222222222222222222222222222222222", profile = "stateful-longhorn"
      }
    }
  }
  assert {
    condition = (
      length(openstack_images_image_v2.talos) == 1 &&
      openstack_compute_instance_v2.node["worker-two"].image_id == "10000000-0000-0000-0000-000000000002" &&
      output.nodes["worker-two"].data_disk_id == "40000000-0000-0000-0000-000000000001"
    )
    error_message = "The old Glance registration may be retired after its last node is gone, preserving the other image and disk."
  }
}
