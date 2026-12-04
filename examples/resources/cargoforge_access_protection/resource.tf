resource "cargoforge_access_protection" "staging" {
  project_id = cargoforge_project.staging.id
  username   = "team"
  password   = var.staging_password
}
