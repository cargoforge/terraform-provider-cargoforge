# Locks the encrypted project "vault" unless someone checks in within a
# week. Every apply checks in, because check_in changes each time.
resource "cargoforge_dead_man_switch" "vault" {
  project_id     = data.cargoforge_project.vault.id
  interval_hours = 168
  check_in       = timestamp()
}
