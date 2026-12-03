mock_provider "aws" {
  mock_resource "aws_vpc" {
    defaults = { id = "vpc-00000000000000001", ipv6_cidr_block = "2001:db8:1200::/56" }
  }
  mock_resource "aws_subnet" {
    defaults = { id = "subnet-00000000000000001" }
  }
  mock_resource "aws_security_group" {
    defaults = { id = "sg-00000000000000001" }
  }
  mock_data "aws_ec2_instance_type" {
    defaults = {
      supported_architectures = ["arm64"], default_vcpus = 2, memory_size = 4096,
      gpus                    = [], fpgas = [], inference_accelerators = [], neuron_devices = [], media_accelerators = [],
    }
  }
}

run "separate_amd64_and_arm64_pools" {
  command = apply
  module {
    source = "./tests/paired"
  }
  override_data {
    target = module.amd64.module.boot.data.aws_ami.talos
    values = {
      id = "ami-00000000000000011", owner_id = "123456789012", architecture = "x86_64", root_device_name = "/dev/xvda", root_device_type = "ebs"
    }
  }
  override_data {
    target = module.arm64.module.boot.data.aws_ami.talos
    values = {
      id = "ami-00000000000000012", owner_id = "123456789012", architecture = "arm64", root_device_name = "/dev/xvda", root_device_type = "ebs"
    }
  }
  override_data {
    target = module.amd64.module.boot.data.aws_ec2_instance_type.selected
    values = { supported_architectures = ["x86_64"] }
  }
  override_resource {
    target = module.amd64.aws_launch_template.pool
    values = { id = "lt-00000000000000011", latest_version = 4 }
  }
  override_resource {
    target = module.arm64.aws_launch_template.pool
    values = { id = "lt-00000000000000012", latest_version = 7 }
  }
  override_resource {
    target = module.amd64.aws_autoscaling_group.pool
    values = { arn = "arn:aws:autoscaling:ca-central-1:123456789012:autoScalingGroup:fixture:amd64" }
  }
  override_resource {
    target = module.arm64.aws_autoscaling_group.pool
    values = { arn = "arn:aws:autoscaling:ca-central-1:123456789012:autoScalingGroup:fixture:arm64" }
  }

  assert {
    condition = (
      output.pools.amd64.autoscaling_group_name == "fixture-dev-fixed-amd" && output.pools.amd64.template_version == 4 &&
      output.pools.arm64.autoscaling_group_name == "fixture-dev-burst-arm" && output.pools.arm64.template_version == 7 &&
      output.pools.amd64.autoscaling_group_arn != output.pools.arm64.autoscaling_group_arn &&
      output.pools.amd64.region == "ca-central-1" && output.pools.arm64.region == "ca-central-1" &&
      keys(output.security_groups) == ["transport"]
    )
    error_message = "Separate architecture pools on the same VPC must retain independent AMI, launch template and ASG identities."
  }
}
