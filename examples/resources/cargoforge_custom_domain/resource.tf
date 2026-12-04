resource "cargoforge_custom_domain" "www" {
  project_id   = cargoforge_project.shop.id
  service_name = "web"
  hostname     = "www.example.com"
}

# With the Cloudflare provider, the DNS records can live next to it.
resource "cloudflare_dns_record" "www" {
  zone_id = var.cloudflare_zone_id
  name    = "www"
  type    = "CNAME"
  content = cargoforge_custom_domain.www.target_hostname
  proxied = false
  ttl     = 300
}

resource "cloudflare_dns_record" "www_acme" {
  count   = cargoforge_custom_domain.www.acme_challenge_record_name == null ? 0 : 1
  zone_id = var.cloudflare_zone_id
  name    = cargoforge_custom_domain.www.acme_challenge_record_name
  type    = "CNAME"
  content = cargoforge_custom_domain.www.acme_challenge_target_hostname
  proxied = false
  ttl     = 300
}
