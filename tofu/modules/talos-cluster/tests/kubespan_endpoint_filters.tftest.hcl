mock_provider "talos" {}

variables {
  cluster = {
    name               = "synthetic"
    endpoint           = "https://192.0.2.10:6443"
    discovery_endpoint = "https://203.0.113.2:3000"
    talos_version      = "v1.14.6"
    kubernetes_version = "1.37.2"
    pod_cidrs          = { ipv4 = "10.40.0.0/16", ipv6 = "fd40::/64" }
    service_cidrs      = { ipv4 = "10.50.0.0/16", ipv6 = "fd50::/112" }
  }
  nodes = {
    cp-one     = { role = "controlplane" }
    worker-one = { role = "worker" }
  }
  worker_pools = { burst = {} }
  bootstrap    = { node = "cp-one", address = "192.0.2.10" }
}

run "cluster_wide_endpoint_filter" {
  variables {
    kubespan_endpoint_filters = ["198.51.100.0/24", "192.0.2.0/24"]
  }

  assert {
    condition = alltrue([
      for config in concat(values(data.talos_machine_configuration.node), values(data.talos_machine_configuration.worker_pool)) :
      [for patch in config.config_patches : patch if contains(["KubeSpanConfig", "KubeSpanEndpointsConfig"], try(yamldecode(patch).kind, ""))] == [<<-YAML
        "advertiseKubernetesNetworks": true
        "allowDownPeerBypass": false
        "apiVersion": "v1alpha1"
        "enabled": true
        "filters":
          "endpoints":
          - ${jsonencode(var.kubespan_endpoint_filters[0])}
          - ${jsonencode(var.kubespan_endpoint_filters[1])}
        "kind": "KubeSpanConfig"
        "mtu": 1420
      YAML
      ]
    ])
    error_message = "Every node and worker pool must get exactly one KubeSpanConfig with the declared endpoint filters."
  }

  assert {
    condition     = !issensitive(output.kubespan_endpoint_filter_patch) && output.kubespan_endpoint_filter_patch == <<-YAML
      "apiVersion": "v1alpha1"
      "filters":
        "endpoints":
        - ${jsonencode(var.kubespan_endpoint_filters[0])}
        - ${jsonencode(var.kubespan_endpoint_filters[1])}
      "kind": "KubeSpanConfig"
    YAML
    error_message = "The live patch must be a non-sensitive KubeSpanConfig document containing only the endpoint filter."
  }
}

run "empty_endpoint_filter" {

  assert {
    condition = alltrue([
      for config in concat(values(data.talos_machine_configuration.node), values(data.talos_machine_configuration.worker_pool)) :
      [for patch in config.config_patches : patch if contains(["KubeSpanConfig", "KubeSpanEndpointsConfig"], try(yamldecode(patch).kind, ""))] == [<<-YAML
        "advertiseKubernetesNetworks": true
        "allowDownPeerBypass": false
        "apiVersion": "v1alpha1"
        "enabled": true
        "kind": "KubeSpanConfig"
        "mtu": 1420
      YAML
      ]
    ])
    error_message = "An empty list must keep the original KubeSpanConfig bytes on every node and worker pool."
  }

  assert {
    condition     = length(var.kubespan_endpoint_filters) == 0 && output.kubespan_endpoint_filter_patch == null
    error_message = "The filter must default to an empty list and leave the live patch unset."
  }
}

run "reject_ipv6_endpoint_filter" {
  command = plan

  variables {
    kubespan_endpoint_filters = ["2001:db8::/64"]
  }

  expect_failures = [var.kubespan_endpoint_filters]
}

run "reject_mapped_ipv6_endpoint_filter" {
  command = plan

  variables {
    kubespan_endpoint_filters = ["::ffff:192.0.2.0/120"]
  }

  expect_failures = [var.kubespan_endpoint_filters]
}

run "reject_negated_endpoint_filter" {
  command = plan

  variables {
    kubespan_endpoint_filters = ["!192.0.2.0/24"]
  }

  expect_failures = [var.kubespan_endpoint_filters]
}

run "reject_malformed_endpoint_filter" {
  command = plan

  variables {
    kubespan_endpoint_filters = ["192.0.2.0/33"]
  }

  expect_failures = [var.kubespan_endpoint_filters]
}

run "reject_empty_endpoint_filter" {
  command = plan

  variables {
    kubespan_endpoint_filters = [""]
  }

  expect_failures = [var.kubespan_endpoint_filters]
}

run "reject_zero_padded_address_endpoint_filter" {
  command = plan

  variables {
    kubespan_endpoint_filters = ["192.0.002.0/24"]
  }

  expect_failures = [var.kubespan_endpoint_filters]
}

run "reject_zero_padded_prefix_endpoint_filter" {
  command = plan

  variables {
    kubespan_endpoint_filters = ["192.0.2.0/024"]
  }

  expect_failures = [var.kubespan_endpoint_filters]
}
