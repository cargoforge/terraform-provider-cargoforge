# Umami analytics with Postgres, a nightly database check and its own
# password-protected address.
#   export CARGOFORGE_API_KEY=...
#   terraform init && terraform apply -var db_password=...

terraform {
  required_providers {
    cargoforge = {
      source = "cargoforge/cargoforge"
    }
  }
}

provider "cargoforge" {}

variable "db_password" {
  type      = string
  sensitive = true
}

resource "cargoforge_project" "analytics" {
  name             = "analytics"
  preferred_region = "eu"
}

resource "cargoforge_env_var" "postgres_password" {
  project_id = cargoforge_project.analytics.id
  key        = "POSTGRES_PASSWORD"
  value      = var.db_password
}

resource "cargoforge_env_var" "database_url" {
  project_id = cargoforge_project.analytics.id
  key        = "DATABASE_URL"
  value      = "postgresql://umami:${var.db_password}@db:5432/umami"
}

resource "cargoforge_deployment" "analytics" {
  project_id   = cargoforge_project.analytics.id
  compose_yaml = file("${path.module}/docker-compose.yml")

  # Variables reach services on the next deploy, so redeploy when one changes.
  triggers = {
    db_password = sha256(var.db_password)
  }
  depends_on = [cargoforge_env_var.postgres_password, cargoforge_env_var.database_url]
}

resource "cargoforge_cron_job" "db_check" {
  name       = "analytics-db-check"
  project_id = cargoforge_project.analytics.id
  image      = "postgres:16"
  command    = ["sh", "-c", "pg_isready -h db -U umami"]
  schedule   = "0 4 * * *"
}

output "urls" {
  value = { for e in cargoforge_deployment.analytics.endpoints : e.service_name => e.url }
}
