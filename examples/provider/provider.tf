terraform {
  required_providers {
    cargoforge = {
      source = "cargoforge/cargoforge"
    }
  }
}

# Reads the API key from CARGOFORGE_API_KEY.
provider "cargoforge" {}
