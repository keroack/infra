# A machine's Incus infrastructure, which every cluster on it shares: its storage pools and its
# server's settings. A consumer names both; the module holds nothing it is not given.

terraform {
  required_providers {
    incus = {
      source  = "lxc/incus"
      version = "~> 1.2"
    }
  }
}

variable "pools" {
  description = "The machine's storage pools, by name: each one's driver, Incus's dir unless named, and its configuration."
  type = map(object({
    driver = optional(string, "dir")
    config = optional(map(string), {})
  }))
  default = {}
}

variable "server" {
  description = "The server settings the module holds; it leaves every other setting as it finds it."
  type        = map(string)
  default     = {}
}

resource "incus_storage_pool" "pool" {
  for_each = var.pools
  name     = each.key
  driver   = each.value.driver
  config   = each.value.config
}

# The server exists before any stack, and the provider adopts it when it creates this.
resource "incus_server" "settings" {
  count  = length(var.server) > 0 ? 1 : 0
  config = var.server
}
