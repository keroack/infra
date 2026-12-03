terraform {
  required_version = ">= 1.13.9"

  required_providers {
    contabo = {
      source  = "contabo/contabo"
      version = "= 0.1.44"
    }
  }
}
