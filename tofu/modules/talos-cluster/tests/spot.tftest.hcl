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
      arn = "arn:aws:autoscaling:ca-central-1:123456789012:autoScalingGroup:fixture:spot"
    }
  }
}

run "render_cluster" {
  command = apply
  variables {
    cluster = {
      name               = "synthetic-spot"
      endpoint           = "https://192.0.2.10:6443"
      discovery_endpoint = "https://192.0.2.2:3000"
      talos_version      = "v1.14.6"
      kubernetes_version = "1.37.2"
      pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
      service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
    }
    nodes = {
      cp-one = { role = "controlplane" }
      worker-one = {
        role   = "worker"
        labels = { "keroack.xyz/capacity" = "spot", "example.org/use" = "build" }
        taints = { "keroack.xyz/capacity" = "spot:NoSchedule" }
      }
    }
    worker_pools = {
      burst-arm = {
        labels = { "keroack.xyz/capacity" = "spot", "example.org/use" = "build" }
        taints = { "keroack.xyz/capacity" = "spot:NoSchedule" }
      }
    }
    bootstrap = { node = "cp-one", address = "192.0.2.10" }
  }
  assert {
    condition = (
      one([
        for p in data.talos_machine_configuration.node["worker-one"].config_patches :
        yamldecode(p) if try(yamldecode(p).kind, "") == "KubeNodeConfig"
        ]) == {
        apiVersion = "v1alpha1"
        kind       = "KubeNodeConfig"
        labels     = { "keroack.xyz/capacity" = "spot", "example.org/use" = "build" }
        taints     = { "keroack.xyz/capacity" = "spot:NoSchedule" }
      } &&
      one([
        for p in data.talos_machine_configuration.node["worker-one"].config_patches :
        yamldecode(p) if try(yamldecode(p).kind, "") == "HostnameConfig"
        ]) == {
        apiVersion = "v1alpha1"
        kind       = "HostnameConfig"
        auto       = "off"
        hostname   = "worker-one"
      }
    )
    error_message = "Fixed worker-one must carry the exact same Spot KubeNodeConfig labels/taints so the Spot refusal isolates static HostnameConfig."
  }
}

run "spot_pool_consumes_shared_worker_config" {
  command = apply
  module {
    source = "../aws-talos-spot-pool"
  }
  variables {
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
    pool = {
      name = "burst-arm", scope = "fixture", region = "ca-central-1", architecture = "arm64", role = "worker", require_ca_qc = true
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
      cluster_id = "synthetic-spot"
      labels     = { "keroack.xyz/capacity" = "spot", "example.org/use" = "build" }
      taints     = { "keroack.xyz/capacity" = "spot:NoSchedule" }
    }
    machine_configuration = run.render_cluster.worker_pool_machine_configurations["burst-arm"]
  }
  assert {
    condition = (
      output.pool.autoscaling_group_name == "synthetic-spot-burst-arm" &&
      output.pool.template_version == 7 &&
      output.pool.autoscaling_group_arn == "arn:aws:autoscaling:ca-central-1:123456789012:autoScalingGroup:fixture:spot"
    )
    error_message = "talos-cluster worker_pool_machine_configurations must compose directly with aws-talos-spot-pool using the real Talos provider."
  }
}

run "spot_pool_refuses_fixed_node_config" {
  command = plan
  module {
    source = "../aws-talos-spot-pool"
  }
  variables {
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
    pool = {
      name = "burst-arm", scope = "fixture", region = "ca-central-1", architecture = "arm64", role = "worker", require_ca_qc = true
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
      cluster_id = "synthetic-spot"
      labels     = { "keroack.xyz/capacity" = "spot", "example.org/use" = "build" }
      taints     = { "keroack.xyz/capacity" = "spot:NoSchedule" }
    }
    machine_configuration = run.render_cluster.machine_configurations["worker-one"]
  }
  expect_failures = [aws_launch_template.pool]
}

run "spot_pool_refuses_mismatched_kubenode_labels" {
  command = plan
  module {
    source = "../aws-talos-spot-pool"
  }
  variables {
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
    pool = {
      name = "burst-arm", scope = "fixture", region = "ca-central-1", architecture = "arm64", role = "worker", require_ca_qc = true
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
      cluster_id = "synthetic-spot"
      labels     = { "keroack.xyz/capacity" = "spot" }
      taints     = { "keroack.xyz/capacity" = "spot:NoSchedule" }
    }
    machine_configuration = run.render_cluster.worker_pool_machine_configurations["burst-arm"]
  }
  expect_failures = [aws_launch_template.pool]
}
