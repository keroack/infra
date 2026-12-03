mock_provider "contabo" {
  mock_resource "contabo_image" {
    defaults = { id = "10000000-0000-0000-0000-000000000001", status = "downloaded", format = "qcow", standard_image = false }
  }
  mock_resource "contabo_instance" {
    defaults = {
      id = "7101"
      ip_config = [{
        v4 = [{ ip = "192.0.2.10", netmask_cidr = 24, gateway = "192.0.2.1" }]
        v6 = [{ ip = "2001:db8::10", netmask_cidr = 64, gateway = "2001:db8::1" }]
      }]
    }
  }
  mock_resource "contabo_firewall" {
    defaults = { id = "50000000-0000-0000-0000-000000000001" }
  }
}

override_resource {
  target = contabo_image.talos["bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"]
  values = { id = "10000000-0000-0000-0000-000000000002", status = "downloaded", format = "qcow", standard_image = false }
}

variables {
  pool = { name = "workers", scope = "fixture", region = "US-east", architecture = "amd64", role = "worker" }
  target = {
    account_id = "fixture-account", product_id = "fixture-product", account_scope = "estate-operator", non_pii = true
  }
  nodes                  = { worker-one = {} }
  machine_configurations = { worker-one = "version: v1alpha1\nmachine: {type: worker}\n" }
  prefixes               = { kubespan_ingress = ["192.0.2.0/24", "2001:db8:1::/64"] }
  selected_image         = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
  images = {
    aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa = {
      version      = "v1.14.6", schematic = "1111111111111111111111111111111111111111111111111111111111111111",
      architecture = "amd64", platform = "nocloud", profile = "stateless-spot",
      url          = "https://images.example/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.qcow2"
    }
    bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb = {
      version      = "v1.14.7", schematic = "2222222222222222222222222222222222222222222222222222222222222222",
      architecture = "amd64", platform = "nocloud", profile = "stateless-spot",
      url          = "https://images.example/bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb.qcow2"
    }
  }
  qualification = {
    custom_images_addon = { receipt = "fixture-custom-images", account_id = "fixture-account" }
    first_boot_guard    = { receipt = "fixture-first-boot-nocloud-a", subject_sha256 = "7854d1ad6263a2b21cd53503998845e1ca13ac1d5fbab14a2c66c8ec639e83e3" }
    delivery            = { receipt = "fixture-config-nocloud-a", subject_sha256 = "7854d1ad6263a2b21cd53503998845e1ca13ac1d5fbab14a2c66c8ec639e83e3" }
  }
}

run "holds_without_qualification_receipts" {
  command = plan
  variables {
    qualification = {}
  }
  assert {
    condition = (
      output.activation.status == "held" && output.activation.subject_sha256 == "7854d1ad6263a2b21cd53503998845e1ca13ac1d5fbab14a2c66c8ec639e83e3" &&
      toset(output.activation.pending) == toset(["custom_images_addon", "first_boot_guard", "configuration_path"]) &&
      length(contabo_image.talos) == 0 && length(contabo_instance.node) == 0 && length(contabo_firewall.pool) == 0
    )
    error_message = "Missing qualification must hold all provider resources and identify each owed proof."
  }
}

run "private_maintenance_qualified_without_nocloud_user_data" {
  command = plan
  variables {
    target = { account_id = "fixture-account", product_id = "fixture-product", account_scope = "estate-operator", non_pii = true, delivery_mode = "private-maintenance" }
    qualification = {
      custom_images_addon = { receipt = "fixture-custom-images", account_id = "fixture-account" }
      first_boot_guard    = { receipt = "fixture-first-boot-private-maintenance-a", subject_sha256 = "6a1dd194b95c41cef3f5139b261ab8eeac16dd5aca56e346d3b1620cb86f2d2e" }
      delivery            = { receipt = "fixture-config-private-maintenance-a", subject_sha256 = "6a1dd194b95c41cef3f5139b261ab8eeac16dd5aca56e346d3b1620cb86f2d2e" }
    }
  }
  assert {
    condition = (
      output.activation.status == "qualified" && contabo_instance.node["worker-one"].user_data == null &&
      one(one(one(contabo_firewall.pool).rules).inbound).dest_ports == toset(["51820"])
    )
    error_message = "The qualified private path leaves user data and the public maintenance API out of the provider plan."
  }
}

run "qualified_custom_image_and_firewall" {
  command = apply

  assert {
    condition = try(
      output.nodes["worker-one"].id == "7101" && output.firewall_id == "50000000-0000-0000-0000-000000000001", false
    )
    error_message = "A qualified custom VPS must publish its identity and attached firewall."
  }
  assert {
    condition = (
      toset([for image in contabo_image.talos : image.id]) == toset([
        "10000000-0000-0000-0000-000000000001", "10000000-0000-0000-0000-000000000002"
        ]) && alltrue([for key, image in contabo_image.talos :
        image.os_type == "Linux" && image.version == var.images[key].version && image.image_url == var.images[key].url
      ]) &&
      contabo_instance.node["worker-one"].product_id == "fixture-product" &&
      contabo_instance.node["worker-one"].region == "US-east" &&
      contabo_instance.node["worker-one"].image_id == "10000000-0000-0000-0000-000000000001" &&
      base64decode(contabo_instance.node["worker-one"].user_data) == var.machine_configurations["worker-one"]
    )
    error_message = "Register the pinned custom images and boot the selected image with the qualified NoCloud data."
  }
  assert {
    condition = (
      one(contabo_firewall.pool).instance_ids == toset([7101]) && one(contabo_firewall.pool).status == "active" &&
      one(one(one(contabo_firewall.pool).rules).inbound).action == "accept" &&
      one(one(one(contabo_firewall.pool).rules).inbound).status == "active" &&
      one(one(one(contabo_firewall.pool).rules).inbound).protocol == "udp" &&
      one(one(one(contabo_firewall.pool).rules).inbound).dest_ports == toset(["51820"]) &&
      one(one(one(one(contabo_firewall.pool).rules).inbound).src_cidr).ipv4 == toset(["192.0.2.0/24"]) &&
      one(one(one(one(contabo_firewall.pool).rules).inbound).src_cidr).ipv6 == toset(["2001:db8:1::/64"]) &&
      output.nodes["worker-one"].ipv4 == "192.0.2.10" && output.nodes["worker-one"].ipv6 == "2001:db8::10"
    )
    error_message = "Attach only the active dual-family KubeSpan rule and normalize both underlay addresses."
  }
}

run "reviewed_new_image_does_not_reinstall_applied_vps" {
  command = plan
  variables {
    selected_image = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
    qualification = {
      custom_images_addon = { receipt = "fixture-custom-images", account_id = "fixture-account" }
      first_boot_guard    = { receipt = "fixture-first-boot-nocloud-b", subject_sha256 = "036a5c07fd7e5d81715448c9794938e7539cf4d9c40e5bffc8b04c9af412c9c7" }
      delivery            = { receipt = "fixture-config-nocloud-b", subject_sha256 = "036a5c07fd7e5d81715448c9794938e7539cf4d9c40e5bffc8b04c9af412c9c7" }
    }
    machine_configurations = { worker-one = "version: v1alpha1\nmachine: {type: worker}\n# new creation-time config\n" }
  }
  plan_options {
    replace = [terraform_data.qualification]
  }
  assert {
    condition = (
      length(contabo_image.talos) == 2 && output.nodes["worker-one"].id == "7101" &&
      contabo_instance.node["worker-one"].image_id == "10000000-0000-0000-0000-000000000001" &&
      base64decode(contabo_instance.node["worker-one"].user_data) == "version: v1alpha1\nmachine: {type: worker}\n"
    )
    error_message = "Routine image and config changes must preserve both registrations and the VPS birth inputs."
  }
}

run "explicit_contabo_birth_replacement_moves_vps" {
  command = plan
  variables {
    selected_image = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
    qualification = {
      custom_images_addon = { receipt = "fixture-custom-images", account_id = "fixture-account" }
      first_boot_guard    = { receipt = "fixture-first-boot-nocloud-b", subject_sha256 = "036a5c07fd7e5d81715448c9794938e7539cf4d9c40e5bffc8b04c9af412c9c7" }
      delivery            = { receipt = "fixture-config-nocloud-b", subject_sha256 = "036a5c07fd7e5d81715448c9794938e7539cf4d9c40e5bffc8b04c9af412c9c7" }
    }
    machine_configurations = { worker-one = "version: v1alpha1\nmachine: {type: worker}\n# new creation-time config\n" }
  }
  plan_options {
    replace = [terraform_data.qualification, terraform_data.birth_image["worker-one"]]
  }
  assert {
    condition     = contabo_instance.node["worker-one"].image_id == "10000000-0000-0000-0000-000000000002"
    error_message = "Replacing a VPS birth record must replace its associated VPS under the newly qualified image."
  }
}

run "refuses_withdrawal_of_applied_qualification" {
  command = plan
  variables {
    qualification = {}
  }
  expect_failures = [terraform_data.qualification]
}

run "refuses_unready_selected_image" {
  command = plan
  override_resource {
    target = contabo_image.talos["aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"]
    values = { id = "10000000-0000-0000-0000-000000000001", status = "downloading", format = "qcow", standard_image = false }
  }
  expect_failures = [contabo_instance.node]
}

run "refuses_arm64" {
  command = plan
  variables {
    pool = { name = "workers", scope = "fixture", region = "US-east", architecture = "arm64", role = "worker" }
  }
  expect_failures = [var.pool]
}

run "refuses_ca_qc" {
  command = plan
  variables {
    pool = { name = "workers", scope = "fixture", region = "US-east", architecture = "amd64", role = "worker", require_ca_qc = true }
  }
  expect_failures = [var.pool]
}

run "refuses_unavailable_dedicated_disk" {
  command = plan
  variables {
    nodes = { worker-one = { data_disk = { name = "worker-data", size_gib = 24 } } }
  }
  expect_failures = [var.nodes]
}

run "refuses_product_tier_account_scope" {
  command = plan
  variables {
    target = { account_id = "fixture-account", product_id = "fixture-product", account_scope = "product-tier-ci", non_pii = true }
  }
  expect_failures = [var.target]
}

run "refuses_unsealed_object_url" {
  command = plan
  variables {
    images = {
      aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa = {
        version      = "v1.14.6", schematic = "1111111111111111111111111111111111111111111111111111111111111111",
        architecture = "amd64", platform = "nocloud", profile = "stateless-spot",
        url          = "https://images.example/latest.qcow2"
      }
    }
  }
  expect_failures = [var.images]
}


run "refuses_changed_delivery_qualification" {
  command = plan
  variables {
    target = { account_id = "fixture-account", product_id = "fixture-product", account_scope = "estate-operator", non_pii = true, delivery_mode = "private-maintenance" }
  }
  plan_options {
    replace = [terraform_data.qualification]
  }
  expect_failures = [terraform_data.qualification]
}

run "refuses_changed_region_under_old_receipts" {
  command = plan
  variables {
    pool = { name = "workers", scope = "fixture", region = "EU", architecture = "amd64", role = "worker" }
  }
  expect_failures = [terraform_data.qualification]
}

run "refuses_changed_product_under_old_receipts" {
  command = plan
  variables {
    target = { account_id = "fixture-account", product_id = "different-product", account_scope = "estate-operator", non_pii = true }
  }
  expect_failures = [terraform_data.qualification]
}

run "refuses_changed_account_under_old_receipts" {
  command = plan
  variables {
    target = { account_id = "different-account", product_id = "fixture-product", account_scope = "estate-operator", non_pii = true }
  }
  expect_failures = [terraform_data.qualification]
}

run "refuses_changed_image_under_old_receipts" {
  command = plan
  variables {
    selected_image = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
  }
  plan_options {
    replace = [terraform_data.qualification]
  }
  expect_failures = [terraform_data.qualification]
}

run "refuses_stale_first_boot_receipt_with_other_receipts_current" {
  command = plan
  variables {
    qualification = {
      custom_images_addon = { receipt = "fixture-custom-images", account_id = "fixture-account" }
      first_boot_guard    = { receipt = "fixture-first-boot-nocloud-a", subject_sha256 = "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff" }
      delivery            = { receipt = "fixture-config-nocloud-a", subject_sha256 = "7854d1ad6263a2b21cd53503998845e1ca13ac1d5fbab14a2c66c8ec639e83e3" }
    }
  }
  plan_options {
    replace = [terraform_data.qualification]
  }
  expect_failures = [terraform_data.qualification]
}

run "refuses_stale_delivery_receipt_with_other_receipts_current" {
  command = plan
  variables {
    qualification = {
      custom_images_addon = { receipt = "fixture-custom-images", account_id = "fixture-account" }
      first_boot_guard    = { receipt = "fixture-first-boot-nocloud-a", subject_sha256 = "7854d1ad6263a2b21cd53503998845e1ca13ac1d5fbab14a2c66c8ec639e83e3" }
      delivery            = { receipt = "fixture-config-nocloud-a", subject_sha256 = "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff" }
    }
  }
  plan_options {
    replace = [terraform_data.qualification]
  }
  expect_failures = [terraform_data.qualification]
}

run "refuses_wrong_addon_account_with_current_subject" {
  command = plan
  variables {
    qualification = {
      custom_images_addon = { receipt = "fixture-custom-images", account_id = "wrong-account" }
      first_boot_guard    = { receipt = "fixture-first-boot-nocloud-a", subject_sha256 = "7854d1ad6263a2b21cd53503998845e1ca13ac1d5fbab14a2c66c8ec639e83e3" }
      delivery            = { receipt = "fixture-config-nocloud-a", subject_sha256 = "7854d1ad6263a2b21cd53503998845e1ca13ac1d5fbab14a2c66c8ec639e83e3" }
    }
  }
  plan_options {
    replace = [terraform_data.qualification]
  }
  expect_failures = [terraform_data.qualification]
}

run "refuses_receipt_id_drift_for_the_same_subject" {
  command = plan
  variables {
    qualification = {
      custom_images_addon = { receipt = "fixture-custom-images", account_id = "fixture-account" }
      first_boot_guard    = { receipt = "another-fixture-first-boot-receipt", subject_sha256 = "7854d1ad6263a2b21cd53503998845e1ca13ac1d5fbab14a2c66c8ec639e83e3" }
      delivery            = { receipt = "fixture-config-nocloud-a", subject_sha256 = "7854d1ad6263a2b21cd53503998845e1ca13ac1d5fbab14a2c66c8ec639e83e3" }
    }
  }
  expect_failures = [terraform_data.qualification]
}

run "refuses_delivery_transition_without_new_node_identity" {
  command = plan
  variables {
    target = { account_id = "fixture-account", product_id = "fixture-product", account_scope = "estate-operator", non_pii = true, delivery_mode = "private-maintenance" }
    qualification = {
      custom_images_addon = { receipt = "fixture-custom-images", account_id = "fixture-account" }
      first_boot_guard    = { receipt = "fixture-first-boot-private-maintenance-a", subject_sha256 = "6a1dd194b95c41cef3f5139b261ab8eeac16dd5aca56e346d3b1620cb86f2d2e" }
      delivery            = { receipt = "fixture-config-private-maintenance-a", subject_sha256 = "6a1dd194b95c41cef3f5139b261ab8eeac16dd5aca56e346d3b1620cb86f2d2e" }
    }
  }
  plan_options {
    replace = [terraform_data.qualification]
  }
  expect_failures = [contabo_instance.node]
}

run "refuses_omitted_contabo_birth_image" {
  command = plan
  variables {
    selected_image = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
    qualification = {
      custom_images_addon = { receipt = "fixture-custom-images", account_id = "fixture-account" }
      first_boot_guard    = { receipt = "fixture-first-boot-nocloud-b", subject_sha256 = "036a5c07fd7e5d81715448c9794938e7539cf4d9c40e5bffc8b04c9af412c9c7" }
      delivery            = { receipt = "fixture-config-nocloud-b", subject_sha256 = "036a5c07fd7e5d81715448c9794938e7539cf4d9c40e5bffc8b04c9af412c9c7" }
    }
    images = {
      bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb = {
        version      = "v1.14.7", schematic = "2222222222222222222222222222222222222222222222222222222222222222",
        architecture = "amd64", platform = "nocloud", profile = "stateless-spot",
        url          = "https://images.example/bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb.qcow2"
      }
    }
  }
  plan_options {
    replace = [terraform_data.qualification]
  }
  expect_failures = [contabo_instance.node]
}

run "restoring_registered_contabo_birth_image_compensates" {
  command = plan
  assert {
    condition = (
      length(contabo_image.talos) == 2 &&
      contabo_instance.node["worker-one"].image_id == "10000000-0000-0000-0000-000000000001"
    )
    error_message = "Restoring the used catalog entry must retain the existing node and its birth image."
  }
}

run "retire_vps_before_retiring_birth_image" {
  command = apply
  variables {
    selected_image = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
    qualification = {
      custom_images_addon = { receipt = "fixture-custom-images", account_id = "fixture-account" }
      first_boot_guard    = { receipt = "fixture-first-boot-nocloud-b", subject_sha256 = "036a5c07fd7e5d81715448c9794938e7539cf4d9c40e5bffc8b04c9af412c9c7" }
      delivery            = { receipt = "fixture-config-nocloud-b", subject_sha256 = "036a5c07fd7e5d81715448c9794938e7539cf4d9c40e5bffc8b04c9af412c9c7" }
    }
    nodes                  = { worker-two = {} }
    machine_configurations = { worker-two = "version: v1alpha1\nmachine: {type: worker}\n" }
  }
  plan_options {
    replace = [terraform_data.qualification]
  }
  assert {
    condition = (
      length(contabo_image.talos) == 2 && keys(contabo_instance.node) == ["worker-two"] &&
      contabo_instance.node["worker-two"].image_id == "10000000-0000-0000-0000-000000000002"
    )
    error_message = "Retire the old VPS and keep both registrations until the new VPS has its own birth image."
  }
}

run "can_retire_contabo_image_after_last_node" {
  command = plan
  variables {
    selected_image = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
    qualification = {
      custom_images_addon = { receipt = "fixture-custom-images", account_id = "fixture-account" }
      first_boot_guard    = { receipt = "fixture-first-boot-nocloud-b", subject_sha256 = "036a5c07fd7e5d81715448c9794938e7539cf4d9c40e5bffc8b04c9af412c9c7" }
      delivery            = { receipt = "fixture-config-nocloud-b", subject_sha256 = "036a5c07fd7e5d81715448c9794938e7539cf4d9c40e5bffc8b04c9af412c9c7" }
    }
    images = {
      bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb = {
        version      = "v1.14.7", schematic = "2222222222222222222222222222222222222222222222222222222222222222",
        architecture = "amd64", platform = "nocloud", profile = "stateless-spot",
        url          = "https://images.example/bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb.qcow2"
      }
    }
    nodes                  = { worker-two = {} }
    machine_configurations = { worker-two = "version: v1alpha1\nmachine: {type: worker}\n" }
  }
  assert {
    condition = (
      length(contabo_image.talos) == 1 && contabo_instance.node["worker-two"].image_id == "10000000-0000-0000-0000-000000000002"
    )
    error_message = "The old catalog entry may be retired after its last VPS is gone."
  }
}
