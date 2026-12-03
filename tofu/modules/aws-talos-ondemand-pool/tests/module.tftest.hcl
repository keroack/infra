mock_provider "aws" {
  mock_data "aws_ami" {
    defaults = {
      id = "ami-00000000000000001", owner_id = "123456789012", architecture = "x86_64", root_device_name = "/dev/xvda", root_device_type = "ebs"
    }
  }
  mock_data "aws_ec2_instance_type" {
    defaults = { supported_architectures = ["x86_64"] }
  }
}

variables {
  pool = { name = "fixed", scope = "fixture", region = "ca-central-1", architecture = "amd64", role = "worker", require_ca_qc = true, longhorn = true }
  network = {
    scope = "fixture", region = "ca-central-1", vpc_id = "vpc-00000000000000001"
    subnets = {
      ca-central-1a = { id = "subnet-00000000000000001" }
      ca-central-1b = { id = "subnet-00000000000000002" }
    }
    security_groups = { transport = "sg-00000000000000001", gateway = "sg-00000000000000002" }
  }
  image = {
    id           = "ami-00000000000000001"
    owner_id     = "123456789012"
    region       = "ca-central-1"
    platform     = "aws"
    architecture = "amd64"
    version      = "v1.14.6"
    schematic    = "1111111111111111111111111111111111111111111111111111111111111111"
    profile      = "stateful-longhorn"
  }
  instance_type = "t3a.medium"
  nodes = {
    stateful-1 = { zone = "ca-central-1a", data_disk = { name = "fixture-longhorn", size_gib = 24 } }
    stateful-2 = { zone = "ca-central-1b", data_disk = { name = "fixture-longhorn-two", size_gib = 24 } }
  }
  machine_configurations = {
    stateful-1 = "version: v1alpha1\nmachine: {type: worker}\n"
    stateful-2 = "version: v1alpha1\nmachine: {type: worker}\n"
  }
}

override_resource {
  target = aws_instance.node["stateful-1"]
  values = {
    id = "i-00000000000000001", private_ip = "10.0.1.10", public_ip = "192.0.2.5", ipv6_addresses = ["2001:db8:1200:1::10"]
  }
}
override_resource {
  target = aws_instance.node["stateful-2"]
  values = { id = "i-00000000000000002" }
}
override_resource {
  target = aws_ebs_volume.data["fixture-longhorn"]
  values = { id = "vol-00000000000000001" }
}

override_resource {
  target = aws_ebs_volume.data["fixture-longhorn-two"]
  values = { id = "vol-00000000000000002" }
}

run "fixed_nodes_and_longhorn_disks" {
  command = apply

  assert {
    condition     = try(output.nodes["stateful-1"].id == "i-00000000000000001" && output.nodes["stateful-1"].data_disk_id == "vol-00000000000000001", false)
    error_message = "A fixed stateful node must publish the instance and dedicated EBS identities."
  }
  assert {
    condition = (
      alltrue([
        for node in values(aws_instance.node) : node.region == "ca-central-1" && node.instance_type == "t3a.medium" && node.ami == "ami-00000000000000001" &&
        node.vpc_security_group_ids == toset(["sg-00000000000000001"]) &&
        one(node.metadata_options).http_tokens == "required" && one(node.metadata_options).http_endpoint == "enabled" && one(node.metadata_options).http_put_response_hop_limit == 1 &&
        one(node.root_block_device).encrypted && one(node.root_block_device).volume_type == "gp3" && one(node.root_block_device).delete_on_termination
      ]) && aws_instance.node["stateful-1"].subnet_id == "subnet-00000000000000001" &&
      aws_instance.node["stateful-2"].subnet_id == "subnet-00000000000000002" &&
      output.nodes["stateful-1"].private_ipv4 == "10.0.1.10" && output.nodes["stateful-1"].public_ipv4 == "192.0.2.5" &&
      contains(output.nodes["stateful-1"].ipv6_addresses, "2001:db8:1200:1::10")
    )
    error_message = "Both fixed nodes must boot the exact AMI in their guarded subnet with IMDSv2, encrypted roots and separate underlay addresses."
  }
  assert {
    condition = (
      toset([for disk in aws_ebs_volume.data : "${disk.id}/${disk.availability_zone}"]) == toset([
        "vol-00000000000000001/ca-central-1a", "vol-00000000000000002/ca-central-1b"
      ]) && alltrue([for disk in aws_ebs_volume.data : disk.encrypted && disk.type == "gp3" && disk.size == 24]) &&
      toset([for attachment in aws_volume_attachment.data : "${attachment.instance_id}/${attachment.volume_id}/${attachment.device_name}"]) == toset([
        "i-00000000000000001/vol-00000000000000001//dev/sdf",
        "i-00000000000000002/vol-00000000000000002//dev/sdf"
      ])
    )
    error_message = "Every Longhorn node gets its own named encrypted same-zone EBS disk and whole-block attachment."
  }
  assert {
    condition     = aws_instance.node["stateful-1"].user_data == var.machine_configurations["stateful-1"]
    error_message = "On-Demand sends the raw Talos config."
  }
}

run "routine_pins_preserve_fixed_node" {
  command = plan
  variables {
    image = {
      id           = "ami-00000000000000002"
      owner_id     = "123456789012"
      region       = "ca-central-1"
      platform     = "aws"
      architecture = "amd64"
      version      = "v1.14.7"
      schematic    = "2222222222222222222222222222222222222222222222222222222222222222"
      profile      = "stateful-longhorn"
    }
    machine_configurations = {
      stateful-1 = "version: v1alpha1\nmachine: {type: worker}\n# changed birth data\n"
      stateful-2 = "version: v1alpha1\nmachine: {type: worker}\n"
    }
  }
  override_data {
    target = module.boot.data.aws_ami.talos
    values = { id = "ami-00000000000000002", owner_id = "123456789012", architecture = "x86_64", root_device_name = "/dev/xvda", root_device_type = "ebs" }
  }
  assert {
    condition = (
      output.nodes["stateful-1"].id == "i-00000000000000001" &&
      aws_instance.node["stateful-1"].ami == "ami-00000000000000001" &&
      aws_instance.node["stateful-1"].user_data == "version: v1alpha1\nmachine: {type: worker}\n" &&
      output.nodes["stateful-1"].data_disk_id == "vol-00000000000000001"
    )
    error_message = "A routine AMI and bootstrap data change must leave the existing node and its dedicated disk intact."
  }
}

run "refuses_ami_architecture_mismatch" {
  command = plan
  override_data {
    target = module.boot.data.aws_ami.talos
    values = { id = "ami-00000000000000001", owner_id = "123456789012", architecture = "arm64", root_device_name = "/dev/xvda", root_device_type = "ebs" }
  }
  expect_failures = [aws_instance.node]
}

run "refuses_instance_architecture_mismatch" {
  command = plan
  override_data {
    target = module.boot.data.aws_ec2_instance_type.selected["t3a.medium"]
    values = { supported_architectures = ["arm64"] }
  }
  expect_failures = [aws_instance.node]
}

run "refuses_unadmitted_scope" {
  command = plan
  variables {
    pool = { name = "fixed", scope = "elsewhere", region = "ca-central-1", architecture = "amd64", role = "worker", require_ca_qc = true, longhorn = true }
  }
  expect_failures = [aws_instance.node, aws_ebs_volume.data]
}

run "refuses_stateful_control_plane" {
  command = plan
  variables {
    pool = { name = "fixed", scope = "fixture", region = "ca-central-1", architecture = "amd64", role = "controlplane", require_ca_qc = true, longhorn = true }
  }
  expect_failures = [var.pool]
}

run "fixed_gateway_control_plane" {
  command = plan
  variables {
    pool = { name = "cp", scope = "fixture", region = "ca-central-1", architecture = "amd64", role = "controlplane", gateway = true }
    image = {
      id           = "ami-00000000000000001"
      owner_id     = "123456789012"
      region       = "ca-central-1"
      platform     = "aws"
      architecture = "amd64"
      version      = "v1.14.6"
      schematic    = "2222222222222222222222222222222222222222222222222222222222222222"
      profile      = "cp-gateway"
    }
    nodes                  = { cp-one = { zone = "ca-central-1a" } }
    machine_configurations = { cp-one = "version: v1alpha1\nmachine: {type: controlplane}\n" }
  }

  assert {
    condition = (
      length(aws_ebs_volume.data) == 0 &&
      aws_instance.node["cp-one"].vpc_security_group_ids == toset(["sg-00000000000000001", "sg-00000000000000002"])
    )
    error_message = "An admitted fixed control-plane gateway takes the extra group and no Longhorn disk."
  }
}

run "refuses_role_mismatched_machine_data" {
  command = plan
  variables {
    machine_configurations = {
      stateful-1 = "version: v1alpha1\nmachine: {type: controlplane}\n"
      stateful-2 = "version: v1alpha1\nmachine: {type: worker}\n"
    }
  }
  expect_failures = [var.machine_configurations]
}

run "refuses_mixed_longhorn_disk_presence" {
  command = plan
  variables {
    nodes = {
      stateful-1 = { zone = "ca-central-1a", data_disk = { name = "fixture-longhorn", size_gib = 24 } }
      stateful-2 = { zone = "ca-central-1b" }
    }
  }
  expect_failures = [var.nodes]
}

run "refuses_bare_node_zone_suffix" {
  command = plan
  variables {
    nodes = {
      stateful-1 = { zone = "a", data_disk = { name = "fixture-longhorn", size_gib = 24 } }
      stateful-2 = { zone = "ca-central-1b", data_disk = { name = "fixture-longhorn-two", size_gib = 24 } }
    }
    network = {
      scope = "fixture", region = "ca-central-1", vpc_id = "vpc-00000000000000001"
      subnets = {
        a             = { id = "subnet-00000000000000001" }
        ca-central-1b = { id = "subnet-00000000000000002" }
      }
      security_groups = { transport = "sg-00000000000000001" }
    }
  }
  expect_failures = [var.nodes]
}

run "refuses_same_address_architecture_drift" {
  command = plan
  variables {
    pool = { name = "fixed", scope = "fixture", region = "ca-central-1", architecture = "arm64", role = "worker", require_ca_qc = true, longhorn = true }
    image = {
      id           = "ami-00000000000000004"
      owner_id     = "123456789012"
      region       = "ca-central-1"
      platform     = "aws"
      architecture = "arm64"
      version      = "v1.14.6"
      schematic    = "4444444444444444444444444444444444444444444444444444444444444444"
      profile      = "stateful-longhorn"
    }
    instance_type = "t4g.medium"
  }
  override_data {
    target = module.boot.data.aws_ami.talos
    values = { id = "ami-00000000000000004", owner_id = "123456789012", architecture = "arm64", root_device_name = "/dev/xvda", root_device_type = "ebs" }
  }
  override_data {
    target = module.boot.data.aws_ec2_instance_type.selected["t4g.medium"]
    values = { supported_architectures = ["arm64"] }
  }
  expect_failures = [aws_instance.node]
}

run "replaces_explicit_birth_state_and_preserves_disks" {
  command = plan
  variables {
    pool = { name = "fixed", scope = "fixture", region = "ca-central-1", architecture = "arm64", role = "worker", require_ca_qc = true, longhorn = true }
    image = {
      id           = "ami-00000000000000004"
      owner_id     = "123456789012"
      region       = "ca-central-1"
      platform     = "aws"
      architecture = "arm64"
      version      = "v1.14.6"
      schematic    = "4444444444444444444444444444444444444444444444444444444444444444"
      profile      = "stateful-longhorn"
    }
    instance_type = "t4g.medium"
    machine_configurations = {
      stateful-1 = "version: v1alpha1\nmachine: {type: worker}\n# approved ARM64 replacement\n"
      stateful-2 = "version: v1alpha1\nmachine: {type: worker}\n# approved ARM64 replacement\n"
    }
  }
  override_data {
    target = module.boot.data.aws_ami.talos
    values = { id = "ami-00000000000000004", owner_id = "123456789012", architecture = "arm64", root_device_name = "/dev/xvda", root_device_type = "ebs" }
  }
  override_data {
    target = module.boot.data.aws_ec2_instance_type.selected["t4g.medium"]
    values = { supported_architectures = ["arm64"] }
  }
  plan_options {
    replace = [terraform_data.birth["stateful-1"], terraform_data.birth["stateful-2"]]
  }

  assert {
    condition = (
      alltrue([for node in values(aws_instance.node) : node.ami == "ami-00000000000000004" && node.instance_type == "t4g.medium"]) &&
      alltrue([for name, node in aws_instance.node : node.user_data == var.machine_configurations[name]]) &&
      output.nodes["stateful-1"].data_disk_id == "vol-00000000000000001" &&
      output.nodes["stateful-2"].data_disk_id == "vol-00000000000000002"
    )
    error_message = "Explicit birth-state replacement must select the new architecture and bootstrap data while preserving both same-zone EBS identities."
  }
}
