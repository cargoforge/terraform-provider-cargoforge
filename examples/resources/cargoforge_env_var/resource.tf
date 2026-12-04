variable "database_url" {
  type      = string
  sensitive = true
}

resource "cargoforge_env_var" "database_url" {
  project_id = cargoforge_project.shop.id
  key        = "DATABASE_URL"
  value      = var.database_url
}
