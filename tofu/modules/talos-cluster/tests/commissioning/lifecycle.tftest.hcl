# Run this fixture separately in a disposable mock checkout with -test-directory=tests/commissioning.
# The last run must refuse the removal of the recorded bootstrap instance. The same
# guard also refuses OpenTofu's automatic test teardown and leaves only mock state.
mock_provider "incus" {}

mock_provider "talos" {
  mock_data "talos_machine_configuration" {
    defaults = { machine_configuration = "version: v1alpha1\nmachine: {type: controlplane}\n" }
  }
  mock_resource "talos_cluster_kubeconfig" {
    defaults = { kubeconfig_raw = "synthetic-kubeconfig" }
  }
}

variables {
  commissioned = true
  running      = true
}

run "commission" {
  module {
    source = "./tests/local"
  }
  assert {
    condition     = terraform_data.authenticated[0].output.node == output.node && output.kubeconfig == "synthetic-kubeconfig"
    error_message = "The selected VM readiness record must precede commissioning and kubeconfig."
  }
}

run "stop_plan" {
  command = plan
  module {
    source = "./tests/local"
  }
  variables {
    running = false
  }
  plan_options {
    target = [module.pool]
  }
  assert {
    condition     = output.node == "cp-one" && output.kubeconfig == "synthetic-kubeconfig"
    error_message = "Stopping the pool must keep the commissioned cluster and VM identities."
  }
}

run "stop" {
  module {
    source = "./tests/local"
  }
  variables {
    running = false
  }
  plan_options {
    target = [module.pool]
  }
}

run "return_plan" {
  command = plan
  module {
    source = "./tests/local"
  }
  plan_options {
    target = [module.pool]
  }
  assert {
    condition     = output.node == "cp-one" && output.kubeconfig == "synthetic-kubeconfig"
    error_message = "Returning the pool must keep the commissioned cluster and VM identities."
  }
}

run "refuse_commissioning_reversal" {
  command = plan
  module {
    source = "./tests/local"
  }
  variables {
    commissioned = false
    running      = false
  }
  assert {
    condition     = output.kubeconfig == "synthetic-kubeconfig"
    error_message = "Reversing commissioning removed the durable bootstrap marker."
  }
}
