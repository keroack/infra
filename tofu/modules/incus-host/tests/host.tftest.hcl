mock_provider "incus" {}

run "pools_take_their_inputs_and_incus_dir_by_default" {
  variables {
    pools = {
      fast = {}
      bulk = { config = { source = "/srv/bulk" } }
      tank = { driver = "zfs" }
    }
  }

  assert {
    condition     = { for name, pool in incus_storage_pool.pool : name => pool.driver } == { fast = "dir", bulk = "dir", tank = "zfs" }
    error_message = "A pool's driver is neither its input's nor Incus's dir."
  }
  assert {
    condition     = incus_storage_pool.pool["bulk"].config == tomap({ source = "/srv/bulk" }) && length(incus_storage_pool.pool["fast"].config) == 0
    error_message = "A pool's configuration is not its input's."
  }
  assert {
    condition     = length(incus_server.settings) == 0
    error_message = "The module takes over server settings that no input names."
  }
}

run "the_server_holds_the_settings_its_inputs_name" {
  variables {
    server = { "core.https_address" = "192.0.2.1:8443" }
  }

  assert {
    condition     = incus_server.settings[0].config == tomap({ "core.https_address" = "192.0.2.1:8443" })
    error_message = "The server holds other settings than its inputs give."
  }
}
