mock_provider "aws" {
  mock_data "aws_ami" {
    defaults = {
      id = "ami-00000000000000003", owner_id = "123456789012", architecture = "arm64", root_device_name = "/dev/xvda", root_device_type = "ebs"
    }
  }
  mock_data "aws_ec2_instance_type" {
    defaults = {
      supported_architectures = ["arm64"], default_vcpus = 2, memory_size = 4096,
      gpus                    = [], fpgas = [], inference_accelerators = [], neuron_devices = [], media_accelerators = [],
    }
  }
  mock_resource "aws_launch_template" {
    defaults = { id = "lt-00000000000000003", latest_version = 7 }
  }
  mock_resource "aws_autoscaling_group" {
    defaults = {
      arn = "arn:aws:autoscaling:ca-central-1:123456789012:autoScalingGroup:fixture:imp"
    }
  }
}

variables {
  pool = { name = "burst-arm", scope = "fixture", region = "ca-central-1", architecture = "arm64", role = "worker", require_ca_qc = true }
  network = {
    scope = "fixture", region = "ca-central-1", vpc_id = "vpc-00000000000000001"
    subnets = {
      ca-central-1a = { id = "subnet-00000000000000001" }
      ca-central-1b = { id = "subnet-00000000000000002" }
    }
    security_groups = {
      transport = "sg-00000000000000001", gateway = "sg-00000000000000002", serving = "sg-00000000000000003"
    }
  }
  image = {
    id           = "ami-00000000000000003"
    owner_id     = "123456789012"
    region       = "ca-central-1"
    platform     = "aws"
    architecture = "arm64"
    version      = "v1.14.6"
    schematic    = "3333333333333333333333333333333333333333333333333333333333333333"
    profile      = "stateless-spot"
  }
  instance_types = ["t4g.medium", "c7g.medium"]
  capacity       = { min = 0, max = 4, autoscale = true }
  scheduling = {
    cluster_id = "fixture-dev"
    labels     = { "keroack.xyz/capacity" = "spot", "example.org/use" = "build" }
    taints     = { "keroack.xyz/capacity" = "spot:NoSchedule" }
  }
  machine_configuration = <<-EOT
    version: v1alpha1
    machine:
      type: worker
      nodeLabels:
        keroack.xyz/capacity: spot
        example.org/use: build
      nodeTaints:
        keroack.xyz/capacity: spot:NoSchedule
  EOT
}

run "arm64_burst_pool" {
  command = apply

  assert {
    condition     = try(output.pool.template_version == 7 && output.pool.autoscaling_group_arn == "arn:aws:autoscaling:ca-central-1:123456789012:autoScalingGroup:fixture:imp", false)
    error_message = "The Spot pool must publish the numeric template version and the scoped ASG ARN."
  }
  assert {
    condition = (
      aws_launch_template.pool.image_id == "ami-00000000000000003" && aws_launch_template.pool.instance_type == "t4g.medium" &&
      aws_launch_template.pool.vpc_security_group_ids == toset(["sg-00000000000000001"]) &&
      base64decode(aws_launch_template.pool.user_data) == var.machine_configuration &&
      one(aws_launch_template.pool.metadata_options).http_endpoint == "enabled" &&
      one(aws_launch_template.pool.metadata_options).http_tokens == "required" &&
      one(aws_launch_template.pool.metadata_options).http_put_response_hop_limit == 1
    )
    error_message = "Launch the first matching worker type on the exact ARM64 AMI with Base64 worker data, IMDSv2 and the transport group only."
  }
  assert {
    condition = (
      one(aws_launch_template.pool.block_device_mappings).device_name == "/dev/xvda" &&
      one(one(aws_launch_template.pool.block_device_mappings).ebs).encrypted == "true" &&
      one(one(aws_launch_template.pool.block_device_mappings).ebs).volume_type == "gp3" &&
      one(one(aws_launch_template.pool.block_device_mappings).ebs).delete_on_termination == "true"
    )
    error_message = "The AMI's sole root block device must be an encrypted disposable gp3 volume."
  }
  assert {
    condition = (
      one(one(one(aws_autoscaling_group.pool.mixed_instances_policy).launch_template).launch_template_specification).version == "7" &&
      one(one(one(aws_autoscaling_group.pool.mixed_instances_policy).launch_template).launch_template_specification).launch_template_id == "lt-00000000000000003" &&
      tolist([for override in one(one(aws_autoscaling_group.pool.mixed_instances_policy).launch_template).override : override.instance_type]) == tolist(["t4g.medium", "c7g.medium"]) &&
      one(one(aws_autoscaling_group.pool.mixed_instances_policy).instances_distribution).on_demand_base_capacity == 0 &&
      one(one(aws_autoscaling_group.pool.mixed_instances_policy).instances_distribution).on_demand_percentage_above_base_capacity == 0 &&
      one(one(aws_autoscaling_group.pool.mixed_instances_policy).instances_distribution).spot_allocation_strategy == "price-capacity-optimized" &&
      aws_autoscaling_group.pool.capacity_rebalance && aws_autoscaling_group.pool.min_size == 0 && aws_autoscaling_group.pool.max_size == 4 &&
      aws_autoscaling_group.pool.desired_capacity == 0 && aws_autoscaling_group.pool.vpc_zone_identifier == toset(["subnet-00000000000000001", "subnet-00000000000000002"])
    )
    error_message = "Burst uses pure Spot with ordered overrides and numeric template pinning across both guarded subnets. The unscaled group starts at zero."
  }
  assert {
    condition = output.pool.autoscaling_group_name == "fixture-dev-burst-arm" && output.pool.name == "burst-arm" && output.pool.region == "ca-central-1" && toset([
      for tag in aws_autoscaling_group.pool.tag : "${tag.key}=${tag.value}/${tag.propagate_at_launch}"
      ]) == toset([
      "k8s.io/cluster-autoscaler/enabled=true/false",
      "k8s.io/cluster-autoscaler/fixture-dev=owned/false",
      "k8s.io/cluster-autoscaler/node-template/label/example.org/use=build/false",
      "k8s.io/cluster-autoscaler/node-template/label/keroack.xyz/capacity=spot/false",
      "k8s.io/cluster-autoscaler/node-template/taint/keroack.xyz/capacity=spot:NoSchedule/false",
    ])
    error_message = "Discovery exposes exactly the cluster ownership and scale-from-zero scheduling tags on the regional ASG."
  }
}

run "controller_owns_replanned_desired_capacity" {
  command = plan
  variables {
    capacity = { min = 0, max = 5, autoscale = true }
  }
  override_resource {
    target = aws_autoscaling_group.pool
    values = {
      arn = "arn:aws:autoscaling:ca-central-1:123456789012:autoScalingGroup:fixture:imp", desired_capacity = 2
    }
  }
  assert {
    condition     = aws_autoscaling_group.pool.max_size == 5 && aws_autoscaling_group.pool.desired_capacity == 2
    error_message = "Changing ASG limits must preserve controller-owned desired capacity."
  }
}

run "refuses_mixed_architectures" {
  command = plan
  override_data {
    target = module.boot.data.aws_ec2_instance_type.selected["c7g.medium"]
    values = {
      supported_architectures = ["x86_64"], default_vcpus = 2, memory_size = 4096,
      gpus                    = [], fpgas = [], inference_accelerators = [], neuron_devices = [], media_accelerators = [],
    }
  }
  expect_failures = [aws_launch_template.pool]
}

run "refuses_mixed_autoscaler_shapes" {
  command = plan
  override_data {
    target = module.boot.data.aws_ec2_instance_type.selected["c7g.medium"]
    values = {
      supported_architectures = ["arm64"], default_vcpus = 2, memory_size = 8192,
      gpus                    = [], fpgas = [], inference_accelerators = [], neuron_devices = [], media_accelerators = [],
    }
  }
  expect_failures = [aws_launch_template.pool]
}

run "refuses_mixed_accelerators" {
  command = plan
  override_data {
    target = module.boot.data.aws_ec2_instance_type.selected["c7g.medium"]
    values = {
      supported_architectures = ["arm64"], default_vcpus = 2, memory_size = 4096,
      gpus                    = [{ count = 1, manufacturer = "Synthetic", memory_size = 8192, name = "fixture" }],
      fpgas                   = [], inference_accelerators = [], neuron_devices = [], media_accelerators = [],
    }
  }
  expect_failures = [aws_launch_template.pool]
}

run "refuses_conflicting_taint" {
  command = plan
  variables {
    scheduling = {
      cluster_id = "fixture-dev"
      labels     = { "keroack.xyz/capacity" = "spot", "example.org/use" = "build" }
      taints     = { "keroack.xyz/capacity" = "spot:NoExecute" }
    }
  }
  expect_failures = [var.scheduling]
}

run "refuses_machine_config_without_taint" {
  command = plan
  variables {
    machine_configuration = "version: v1alpha1\nmachine: {type: worker, nodeLabels: {keroack.xyz/capacity: spot, example.org/use: build}}\n"
  }
  expect_failures = [aws_launch_template.pool]
}

run "refuses_stateful_spot" {
  command = plan
  variables {
    pool = { name = "burst-arm", scope = "fixture", region = "ca-central-1", architecture = "arm64", role = "worker", longhorn = true }
  }
  expect_failures = [var.pool]
}

run "refuses_autoscaled_desired_capacity" {
  command = plan
  variables {
    capacity = { min = 0, max = 4, desired = 0, autoscale = true }
  }
  expect_failures = [var.capacity]
}

run "refuses_oversize_utf8_user_data" {
  command = plan
  variables {
    machine_configuration = <<-EOT
      version: v1alpha1
      machine:
        type: worker
        nodeLabels:
          keroack.xyz/capacity: spot
          example.org/use: build
        nodeTaints:
          keroack.xyz/capacity: spot:NoSchedule
      # ${join("", [for index in range(1024) : "雪雪雪雪雪雪"])}
    EOT
  }
  expect_failures = [var.machine_configuration]
}

run "fixed_capacity_has_no_controller_tags" {
  command = plan
  variables {
    capacity = { min = 1, max = 4, desired = 3 }
  }
  assert {
    condition     = aws_autoscaling_group.pool.min_size == 1 && aws_autoscaling_group.pool.desired_capacity == 3 && length(aws_autoscaling_group.pool.tag) == 0
    error_message = "A fixed Spot group takes the declared desired capacity and stays outside controller discovery."
  }
}

run "refuses_gateway_even_when_flag_is_a_string" {
  command = plan
  variables {
    pool = { name = "burst-arm", scope = "fixture", region = "ca-central-1", architecture = "arm64", role = "worker", gateway = "true" }
  }
  expect_failures = [var.pool]
}

run "serving_spot_uses_transport_and_tunnel_egress" {
  command = plan
  variables {
    pool = { name = "burst-arm", scope = "fixture", region = "ca-central-1", architecture = "arm64", role = "worker", serving = true }
  }
  assert {
    condition     = aws_launch_template.pool.vpc_security_group_ids == toset(["sg-00000000000000001", "sg-00000000000000003"])
    error_message = "Serving workers get the transport and Tunnel egress groups while remaining fenced from the fixed gateway group."
  }
}

run "refuses_labels_absent_from_autoscaler_template" {
  command = plan
  variables {
    machine_configuration = <<-EOT
      version: v1alpha1
      machine:
        type: worker
        nodeLabels:
          keroack.xyz/capacity: spot
          example.org/use: build
          example.org/extra: private
        nodeTaints:
          keroack.xyz/capacity: spot:NoSchedule
    EOT
  }
  expect_failures = [aws_launch_template.pool]
}

run "refuses_bare_network_zone_suffix" {
  command = plan
  variables {
    network = {
      scope           = "fixture", region = "ca-central-1", vpc_id = "vpc-00000000000000001"
      subnets         = { a = { id = "subnet-00000000000000001" } }
      security_groups = { transport = "sg-00000000000000001" }
    }
  }
  expect_failures = [aws_launch_template.pool]
}

run "refuses_static_broadcast_hostname" {
  command = plan
  variables {
    machine_configuration = <<-EOT
      version: v1alpha1
      machine:
        type: worker
        nodeLabels:
          keroack.xyz/capacity: spot
          example.org/use: build
        nodeTaints:
          keroack.xyz/capacity: spot:NoSchedule
      ---
      apiVersion: v1alpha1
      kind: HostnameConfig
      hostname: synthetic
    EOT
  }
  expect_failures = [aws_launch_template.pool]
}

run "refuses_legacy_static_broadcast_hostname" {
  command = plan
  variables {
    machine_configuration = <<-EOT
      version: v1alpha1
      machine:
        type: worker
        network:
          hostname: synthetic
        nodeLabels:
          keroack.xyz/capacity: spot
          example.org/use: build
        nodeTaints:
          keroack.xyz/capacity: spot:NoSchedule
    EOT
  }
  expect_failures = [aws_launch_template.pool]
}

run "refuses_disabled_automatic_spot_hostname" {
  command = plan
  variables {
    machine_configuration = <<-EOT
      version: v1alpha1
      machine:
        type: worker
        nodeLabels:
          keroack.xyz/capacity: spot
          example.org/use: build
        nodeTaints:
          keroack.xyz/capacity: spot:NoSchedule
      ---
      apiVersion: v1alpha1
      kind: HostnameConfig
      auto: "off"
    EOT
  }
  expect_failures = [aws_launch_template.pool]
}

run "accepts_talos_v114_kubenode_scheduling" {
  command = apply
  variables {
    machine_configuration = <<-EOT
      version: v1alpha1
      machine:
        type: worker
      ---
      apiVersion: v1alpha1
      kind: HostnameConfig
      auto: stable
      ---
      apiVersion: v1alpha1
      kind: KubeNodeConfig
      labels:
        keroack.xyz/capacity: spot
        example.org/use: build
      taints:
        keroack.xyz/capacity: spot:NoSchedule
    EOT
  }
  assert {
    condition     = base64decode(aws_launch_template.pool.user_data) == var.machine_configuration
    error_message = "Spot pools must accept native Talos v1.14 KubeNodeConfig labels and taints with automatic hostnames."
  }
}

run "refuses_conflicting_v1alpha1_and_kubenode_scheduling" {
  command = plan
  variables {
    machine_configuration = <<-EOT
      version: v1alpha1
      machine:
        type: worker
        nodeLabels:
          keroack.xyz/capacity: spot
          example.org/use: build
        nodeTaints:
          keroack.xyz/capacity: spot:NoSchedule
      ---
      apiVersion: v1alpha1
      kind: KubeNodeConfig
      labels:
        keroack.xyz/capacity: spot
        example.org/use: build
      taints:
        keroack.xyz/capacity: spot:NoSchedule
    EOT
  }
  expect_failures = [aws_launch_template.pool]
}

run "refuses_duplicate_kubenode_documents" {
  command = plan
  variables {
    machine_configuration = <<-EOT
      version: v1alpha1
      machine:
        type: worker
      ---
      apiVersion: v1alpha1
      kind: KubeNodeConfig
      labels:
        keroack.xyz/capacity: spot
        example.org/use: build
      ---
      apiVersion: v1alpha1
      kind: KubeNodeConfig
      taints:
        keroack.xyz/capacity: spot:NoSchedule
    EOT
  }
  expect_failures = [aws_launch_template.pool]
}
