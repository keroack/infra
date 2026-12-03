mock_provider "incus" {}

mock_provider "talos" {
  mock_data "talos_machine_configuration" {
    defaults = { machine_configuration = "version: v1alpha1\nmachine: {type: controlplane}\n" }
  }
}

run "cold_pool" {
  module {
    source = "./tests/local"
  }
  variables {
    running      = false
    commissioned = false
  }
  assert {
    condition     = output.node == "cp-one" && output.kubeconfig == null
    error_message = "Cold provisioning must render and deliver configuration while leaving bootstrap and kubeconfig dormant."
  }
}

run "ready_control_plane" {
  command = plan
  module {
    source = "./tests/local"
  }
  variables {
    running      = true
    commissioned = true
  }
  assert {
    condition     = terraform_data.authenticated[0].input.node == output.node && issensitive(output.kubeconfig)
    error_message = "The authenticated selected-node witness must be obtained from the pool-to-core edge before commissioning."
  }
}
