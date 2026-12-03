variables {
  pool = { name = "workers", scope = "fixture", region = "BHS5", architecture = "amd64", role = "worker", longhorn = true }
  nodes = {
    worker-one = { data_disk = { name = "worker-data-one", size_gib = 24 } }
    worker-two = { data_disk = { name = "worker-data-two", size_gib = 24 } }
  }
  machine_configurations = {
    worker-one = "version: v1alpha1\nmachine: {type: worker}\n"
    worker-two = "version: v1alpha1\nmachine: {type: worker}\n"
  }
  platform = "openstack"
  images = {
    approved = {
      version   = "v1.14.6", architecture = "amd64", platform = "openstack", profile = "stateful-longhorn",
      schematic = "1111111111111111111111111111111111111111111111111111111111111111"
    },
    other = {
      version   = "v1.14.6", architecture = "amd64", platform = "openstack", profile = "stateless-spot",
      schematic = "2222222222222222222222222222222222222222222222222222222222222222"
    }
  }
  selected_image = "approved"
  flows          = ["kubespan_ingress"]
  prefixes       = { kubespan_ingress = ["192.0.2.0/24"] }
}

run "refuses_partial_longhorn_pool" {
  command = plan
  module {
    source = "../talos-vps-pool-inputs"
  }
  variables {
    nodes = {
      worker-one = { data_disk = { name = "worker-data-one", size_gib = 24 } }
      worker-two = {}
    }
  }
  expect_failures = [var.nodes]
}

run "refuses_conflicting_image_profile" {
  command = plan
  module {
    source = "../talos-vps-pool-inputs"
  }
  variables {
    selected_image = "other"
  }
  expect_failures = [var.selected_image]
}

run "refuses_undeclared_api_listener" {
  command = plan
  module {
    source = "../talos-vps-pool-inputs"
  }
  variables {
    prefixes = { kubespan_ingress = ["192.0.2.0/24"], talos_api = ["0.0.0.0/0", "::/0"] }
  }
  expect_failures = [var.prefixes]
}
