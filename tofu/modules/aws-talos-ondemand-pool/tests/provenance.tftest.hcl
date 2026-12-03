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
  pool           = { name = "fixed", scope = "fixture", region = "ca-central-1", architecture = "amd64", role = "worker" }
  instance_types = ["t3a.medium"]
  network = {
    scope           = "fixture"
    region          = "ca-central-1"
    vpc_id          = "vpc-00000000000000001"
    subnets         = { ca-central-1a = { id = "subnet-00000000000000001" } }
    security_groups = { transport = "sg-00000000000000001" }
  }
}

run "binds_the_exact_ami_query" {
  command = plan
  module {
    source = "../aws-talos-pool-inputs"
  }
  variables {
    image = {
      id           = "ami-00000000000000001"
      owner_id     = "123456789012"
      region       = "ca-central-1"
      platform     = "aws"
      architecture = "amd64"
      version      = "v1.14.6"
      schematic    = "1111111111111111111111111111111111111111111111111111111111111111"
      profile      = "stateless-spot"
    }
  }
  assert {
    condition = (
      data.aws_ami.talos.region == "ca-central-1" && !data.aws_ami.talos.most_recent &&
      data.aws_ami.talos.owners == tolist(["123456789012"]) &&
      one(data.aws_ami.talos.filter).name == "image-id" &&
      one(data.aws_ami.talos.filter).values == toset(["ami-00000000000000001"])
    )
    error_message = "Only the pinned owner and exact AMI ID may satisfy the regional lookup."
  }
}

run "refuses_regional_ami_provenance_mismatch" {
  command = plan
  module {
    source = "../aws-talos-pool-inputs"
  }
  variables {
    image = {
      id           = "ami-00000000000000001"
      owner_id     = "123456789012"
      region       = "us-east-1"
      platform     = "aws"
      architecture = "amd64"
      version      = "v1.14.6"
      schematic    = "1111111111111111111111111111111111111111111111111111111111111111"
      profile      = "stateless-spot"
    }
  }
  expect_failures = [data.aws_ami.talos]
}
