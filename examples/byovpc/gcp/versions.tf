terraform {
  required_providers {
    redpanda = {
      source = "redpanda-data/redpanda"
    }
    google = {
      source  = "hashicorp/google"
      version = "~> 8.0"
    }
  }
}
