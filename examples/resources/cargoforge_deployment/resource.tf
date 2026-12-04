resource "cargoforge_deployment" "shop" {
  project_id   = cargoforge_project.shop.id
  compose_yaml = file("${path.module}/docker-compose.yml")

  # Set variables first, so the first deploy already has them.
  depends_on = [cargoforge_env_var.database_url]
}

output "urls" {
  value = { for e in cargoforge_deployment.shop.endpoints : e.service_name => e.url }
}
