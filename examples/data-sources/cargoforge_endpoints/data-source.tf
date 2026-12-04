data "cargoforge_endpoints" "shop" {
  project_id = data.cargoforge_project.shop.id
}

output "web_url" {
  value = one([for e in data.cargoforge_endpoints.shop.endpoints : e.url if e.service_name == "web"])
}
