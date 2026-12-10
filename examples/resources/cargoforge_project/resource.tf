resource "cargoforge_project" "shop" {
  name             = "shop"
  preferred_region = "eu"
  always_on        = true

  # Outbound connections go only to these and the compose file's
  # x-cargoforge.egress hosts (docs: Outbound connections).
  egress_allowed_hosts = ["api.stripe.com", "smtp.resend.com"]
}
