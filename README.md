# Terraform provider for CargoForge

Manage CargoForge projects, deployments, environment variables, cron jobs, custom domains and password protection with Terraform or OpenTofu.

```hcl
terraform {
  required_providers {
    cargoforge = {
      source = "cargoforge/cargoforge"
    }
  }
}

provider "cargoforge" {} # reads CARGOFORGE_API_KEY

resource "cargoforge_project" "shop" {
  name             = "shop"
  preferred_region = "eu"
}

resource "cargoforge_env_var" "stripe" {
  project_id = cargoforge_project.shop.id
  key        = "STRIPE_KEY"
  value      = var.stripe_key
}

resource "cargoforge_deployment" "shop" {
  project_id   = cargoforge_project.shop.id
  compose_yaml = file("docker-compose.yml")
  triggers     = { stripe = sha256(var.stripe_key) }
  depends_on   = [cargoforge_env_var.stripe]
}

output "urls" {
  value = { for e in cargoforge_deployment.shop.endpoints : e.service_name => e.url }
}
```

It uses the [REST API](https://cargoforge.dev/automate/api/), so it needs the Cargo plan and an API key from the dashboard. A Deploy key does everything except delete a project. Give Terraform a Full access key if it should destroy projects too.

Every resource and data source is described in [docs/](docs/), and there's a fuller example in [examples/complete](examples/complete).

## What to know

- A change to `compose_yaml` or `triggers` ships a new deployment. If someone deploys to the project from the dashboard, the CLI or a connected repo, the next apply puts the Terraform file back. Idle pausing isn't treated as a change.
- Project variables reach services on the next deploy. Put a hash of the value in the deployment's `triggers` to redeploy when it changes.
- The API never returns variable values or passwords. They're kept in the Terraform state, so keep the state somewhere private. A value changed outside Terraform isn't noticed; a deleted variable is.
- Destroying a `cargoforge_deployment` stops the app. Destroying the project deletes it and all its data.
- Encrypted volumes, backups, autoscaling, teams and API keys aren't managed here yet.

## Development

```sh
go test ./...        # acceptance-style tests against a mock API; needs terraform on PATH or TF_ACC_TERRAFORM_PATH
go generate ./...    # regenerate docs/ from the schema and examples/
```

To try a local build, run `go install` and point Terraform at it in `~/.terraformrc`:

```hcl
provider_installation {
  dev_overrides {
    "cargoforge/cargoforge" = "/home/you/go/bin"
  }
  direct {}
}
```

## Releasing

The code lives in `terraform-provider/` of the main CargoForge repo and is copied to the public `github.com/cargoforge/terraform-provider-cargoforge` repo, which the Terraform Registry reads. Once, in that repo: add the secrets `GPG_PRIVATE_KEY` and `PASSPHRASE`, add the public key at registry.terraform.io under Settings, GPG Keys, and publish the repo from the registry. Then each `v*` tag runs GoReleaser, which builds every platform and makes a signed GitHub Release that the registry picks up.
