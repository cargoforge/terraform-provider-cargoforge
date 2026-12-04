resource "cargoforge_cron_job" "nightly_backup" {
  name       = "nightly-backup"
  project_id = cargoforge_project.shop.id
  image      = "postgres:16"
  command    = ["sh", "-c", "pg_dump \"$DATABASE_URL\" | gzip > /tmp/dump.gz && ./upload /tmp/dump.gz"]
  schedule   = "0 3 * * *"
  timezone   = "Europe/Berlin"

  environment = {
    BUCKET = "shop-backups"
  }
}
