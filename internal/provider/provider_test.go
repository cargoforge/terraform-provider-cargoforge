package provider

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// These are acceptance-style tests: real Terraform plans and applies
// against the provider, with an in-memory mock of the CargoForge API
// (mock_api_test.go) in place of api.cargoforge.dev. They run with plain
// `go test`; terraform-plugin-testing finds or downloads a terraform binary
// (set TF_ACC_TERRAFORM_PATH to use your own).

var factories = map[string]func() (tfprotov6.ProviderServer, error){
	"cargoforge": providerserver.NewProtocol6WithError(New("test")()),
}

func init() { pollInterval = 10 * time.Millisecond }

const composeV1 = `services:
  web:
    image: nginx:1.27
    ports: ["80"]
`

const composeV2 = `services:
  web:
    image: nginx:1.28
    ports: ["80"]
  api:
    image: ghcr.io/example/api:2
    ports: ["8080"]
`

func stackConfig(compose, secret, schedule string, envVars string) string {
	return fmt.Sprintf(`
resource "cargoforge_project" "app" {
  name             = "shop"
  preferred_region = "eu"
  always_on        = true
  egress_allowed_hosts = ["api.stripe.com"]
}

resource "cargoforge_env_var" "db" {
  project_id = cargoforge_project.app.id
  key        = "DATABASE_URL"
  value      = %q
}

resource "cargoforge_deployment" "app" {
  project_id   = cargoforge_project.app.id
  compose_yaml = %q
  depends_on   = [cargoforge_env_var.db]
}

resource "cargoforge_custom_domain" "www" {
  project_id   = cargoforge_project.app.id
  service_name = "web"
  hostname     = "www.example.com"
}

resource "cargoforge_access_protection" "app" {
  project_id = cargoforge_project.app.id
  username   = "team"
  password   = "correct horse battery"
}

resource "cargoforge_cron_job" "backup" {
  name        = "nightly-backup"
  project_id  = cargoforge_project.app.id
  image       = "postgres:16"
  command     = ["sh", "-c", "pg_dump > /backup.sql"]
  schedule    = %q
  environment = %s
}

data "cargoforge_endpoints" "app" {
  project_id = cargoforge_project.app.id
  depends_on = [cargoforge_deployment.app]
}

data "cargoforge_project" "byname" {
  name       = "shop"
  depends_on = [cargoforge_access_protection.app]
}
`, secret, compose, schedule, envVars)
}

func TestAccFullStack(t *testing.T) {
	api := newMockAPI(t)
	var firstDeployment string

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		CheckDestroy: func(*terraform.State) error {
			api.mu.Lock()
			defer api.mu.Unlock()
			if len(api.projects) != 0 || len(api.cronJobs) != 0 {
				return fmt.Errorf("left behind: %d projects, %d cron jobs", len(api.projects), len(api.cronJobs))
			}
			return nil
		},
		Steps: []resource.TestStep{
			{
				Config: stackConfig(composeV1, "postgres://a", "0 3 * * *", `{ PGPASSWORD = "one" }`),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("cargoforge_project.app", "name", "shop"),
					resource.TestCheckResourceAttr("cargoforge_project.app", "always_on", "true"),
					resource.TestCheckResourceAttr("cargoforge_project.app", "status", "active"),
					resource.TestCheckResourceAttr("cargoforge_project.app", "access_protected", "false"),
					resource.TestCheckResourceAttr("cargoforge_project.app", "egress_policy", "allowlist"),
					resource.TestCheckTypeSetElemAttr("cargoforge_project.app", "egress_allowed_hosts.*", "api.stripe.com"),
					resource.TestCheckResourceAttr("cargoforge_env_var.db", "key", "DATABASE_URL"),
					resource.TestCheckResourceAttr("cargoforge_deployment.app", "version", "1"),
					resource.TestCheckResourceAttr("cargoforge_deployment.app", "actual_state", "running"),
					resource.TestCheckResourceAttr("cargoforge_deployment.app", "endpoints.#", "1"),
					resource.TestCheckResourceAttr("cargoforge_deployment.app", "endpoints.0.url", "https://web-shop.cargoforge.app"),
					resource.TestCheckResourceAttr("cargoforge_custom_domain.www", "target_hostname", "direct.cargoforge.app"),
					resource.TestCheckResourceAttr("cargoforge_custom_domain.www", "acme_challenge_record_name", "_acme-challenge.www.example.com"),
					resource.TestCheckResourceAttr("cargoforge_custom_domain.www", "verified", "false"),
					resource.TestCheckResourceAttr("cargoforge_cron_job.backup", "enabled", "true"),
					resource.TestCheckResourceAttr("cargoforge_cron_job.backup", "timezone", "UTC"),
					resource.TestCheckResourceAttr("cargoforge_cron_job.backup", "command.#", "3"),
					resource.TestCheckResourceAttr("data.cargoforge_endpoints.app", "endpoints.0.hostname", "web-shop.cargoforge.app"),
					resource.TestCheckResourceAttrPair("data.cargoforge_project.byname", "id", "cargoforge_project.app", "id"),
					resource.TestCheckResourceAttr("data.cargoforge_project.byname", "access_protected", "true"),
					func(s *terraform.State) error {
						firstDeployment = s.RootModule().Resources["cargoforge_deployment.app"].Primary.ID
						api.mu.Lock()
						defer api.mu.Unlock()
						for id, vars := range api.envVars {
							if vars["DATABASE_URL"] != "postgres://a" {
								return fmt.Errorf("project %s: DATABASE_URL = %q", id, vars["DATABASE_URL"])
							}
						}
						for _, pw := range api.accessPass {
							if pw != "correct horse battery" {
								return fmt.Errorf("password = %q", pw)
							}
						}
						return nil
					},
				),
			},
			{
				// A new compose file ships a new deployment; other changes are in place.
				Config: stackConfig(composeV2, "postgres://b", "30 4 * * *", `{ PGPASSWORD = "two", PGHOST = "db" }`),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("cargoforge_deployment.app", "version", "2"),
					resource.TestCheckResourceAttr("cargoforge_deployment.app", "endpoints.#", "2"),
					resource.TestCheckResourceAttr("cargoforge_cron_job.backup", "schedule", "30 4 * * *"),
					resource.TestCheckResourceAttr("cargoforge_cron_job.backup", "environment.%", "2"),
					func(s *terraform.State) error {
						id := s.RootModule().Resources["cargoforge_deployment.app"].Primary.ID
						if id == firstDeployment {
							return fmt.Errorf("deployment ID didn't change")
						}
						api.mu.Lock()
						defer api.mu.Unlock()
						for _, vars := range api.envVars {
							if vars["DATABASE_URL"] != "postgres://b" {
								return fmt.Errorf("DATABASE_URL = %q", vars["DATABASE_URL"])
							}
						}
						for _, deps := range api.deployments {
							if deps[0]["desired_state"] != "stopped" {
								return fmt.Errorf("old deployment not replaced: %v", deps[0])
							}
						}
						for _, env := range api.cronEnv {
							if env["PGPASSWORD"] != "two" || env["PGHOST"] != "db" {
								return fmt.Errorf("cron env = %v", env)
							}
						}
						return nil
					},
				),
			},
			{ResourceName: "cargoforge_project.app", ImportState: true, ImportStateVerify: true},
			{ResourceName: "cargoforge_cron_job.backup", ImportState: true, ImportStateVerify: true,
				ImportStateVerifyIgnore: []string{"environment", "next_run_at"}},
			{ResourceName: "cargoforge_custom_domain.www", ImportState: true, ImportStateVerify: true,
				ImportStateIdFunc: importID("cargoforge_custom_domain.www", "project_id", "id")},
			{ResourceName: "cargoforge_env_var.db", ImportState: true, ImportStateVerify: true,
				ImportStateVerifyIgnore: []string{"value"}},
			{ResourceName: "cargoforge_access_protection.app", ImportState: true, ImportStateVerify: true,
				ImportStateVerifyIgnore: []string{"password"}},
			{ResourceName: "cargoforge_deployment.app", ImportState: true, ImportStateVerify: true,
				ImportStateIdFunc:       importID("cargoforge_deployment.app", "project_id", "id"),
				ImportStateVerifyIgnore: []string{"notices"}},
		},
	})

	// Destroy stopped the app before deleting the project.
	if api.count("POST /projects/") == 0 || api.count("DELETE /projects/") == 0 {
		t.Fatalf("expected deploy and delete calls, got %v", api.requests)
	}
}

func importID(name, a, b string) resource.ImportStateIdFunc {
	return func(s *terraform.State) (string, error) {
		rs := s.RootModule().Resources[name]
		return rs.Primary.Attributes[a] + "/" + rs.Primary.Attributes[b], nil
	}
}

const minimalDeploy = `
resource "cargoforge_project" "app" { name = "shop" }

resource "cargoforge_deployment" "app" {
  project_id   = cargoforge_project.app.id
  compose_yaml = %q
}
`

func TestAccImportedProjectWithoutRegionInConfigIsKept(t *testing.T) {
	api := newMockAPI(t)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			{
				PreConfig: func() {
					api.mu.Lock()
					defer api.mu.Unlock()
					api.projects["existing"] = map[string]any{
						"id": "existing", "name": "old", "status": "active", "always_on": false,
						"block_crawlers_on_wake": false, "browser_only_wake": false, "access_protected": false,
						"preferred_region": "us", "preferred_location": "ash",
					}
				},
				Config:             `resource "cargoforge_project" "old" { name = "old" }`,
				ResourceName:       "cargoforge_project.old",
				ImportState:        true,
				ImportStateId:      "existing",
				ImportStatePersist: true,
			},
			{
				// No replacement planned although region isn't in the config.
				Config:   `resource "cargoforge_project" "old" { name = "old" }`,
				PlanOnly: true,
			},
		},
	})
}

func TestAccDeploymentFailureFailsApply(t *testing.T) {
	api := newMockAPI(t)
	api.failDeploys = true
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{{
			Config:      fmt.Sprintf(minimalDeploy, composeV1),
			ExpectError: regexp.MustCompile(`failed: image not found`),
		}},
	})
}

func TestAccInvalidComposeIsRefused(t *testing.T) {
	newMockAPI(t)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{{
			Config:      fmt.Sprintf(minimalDeploy, "version: '3'\n"),
			ExpectError: regexp.MustCompile(`The file has no services`),
		}},
	})
}

func TestAccDeployOutsideTerraformIsDrift(t *testing.T) {
	api := newMockAPI(t)
	cfg := fmt.Sprintf(minimalDeploy, composeV1)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			{Config: cfg},
			{
				// Someone deploys from the dashboard: Terraform puts its file back.
				PreConfig: func() {
					api.mu.Lock()
					defer api.mu.Unlock()
					for pid, deps := range api.deployments {
						deps[0]["desired_state"], deps[0]["actual_state"] = "stopped", "stopped"
						api.deployments[pid] = append(deps, map[string]any{
							"id": "outside", "project_id": pid, "version": 2, "status": "running",
							"desired_state": "running", "actual_state": "running", "last_error": nil, "_polls": 0,
						})
					}
				},
				Config: cfg,
				Check:  resource.TestCheckResourceAttr("cargoforge_deployment.app", "version", "3"),
			},
			{
				// Idle pausing isn't drift.
				PreConfig: func() {
					api.mu.Lock()
					defer api.mu.Unlock()
					for _, deps := range api.deployments {
						last := deps[len(deps)-1]
						last["desired_state"], last["actual_state"] = "paused", "paused"
					}
				},
				Config:   cfg,
				PlanOnly: true,
			},
		},
	})
}

func TestAccTriggersRedeploy(t *testing.T) {
	newMockAPI(t)
	cfg := func(v string) string {
		return fmt.Sprintf(`
resource "cargoforge_project" "app" { name = "shop" }
resource "cargoforge_deployment" "app" {
  project_id       = cargoforge_project.app.id
  compose_yaml     = %q
  triggers         = { secret = %q }
}
`, composeV1, v)
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			{Config: cfg("a"), Check: resource.TestCheckResourceAttr("cargoforge_deployment.app", "version", "1")},
			{Config: cfg("b"), Check: resource.TestCheckResourceAttr("cargoforge_deployment.app", "version", "2")},
			{
				// Changing only how long to wait doesn't redeploy.
				Config: strings.Replace(cfg("b"), "triggers", "timeout_seconds = 60\n  triggers", 1),
				Check:  resource.TestCheckResourceAttr("cargoforge_deployment.app", "version", "2"),
			},
		},
	})
}

func TestAccEnvVarDeletedOutsideIsRecreated(t *testing.T) {
	api := newMockAPI(t)
	cfg := `
resource "cargoforge_project" "app" { name = "shop" }
resource "cargoforge_env_var" "k" {
  project_id = cargoforge_project.app.id
  key        = "TOKEN"
  value      = "s3cret"
}
`
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			{Config: cfg},
			{
				PreConfig: func() {
					api.mu.Lock()
					defer api.mu.Unlock()
					for _, vars := range api.envVars {
						delete(vars, "TOKEN")
					}
				},
				Config: cfg,
				Check: func(*terraform.State) error {
					api.mu.Lock()
					defer api.mu.Unlock()
					for _, vars := range api.envVars {
						if vars["TOKEN"] != "s3cret" {
							return fmt.Errorf("TOKEN not restored: %v", vars)
						}
					}
					return nil
				},
			},
		},
	})
}

func TestAccCronJobDisabledAndCleared(t *testing.T) {
	api := newMockAPI(t)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			{
				Config: `
resource "cargoforge_cron_job" "r" {
  name     = "report"
  image    = "alpine:3"
  command  = ["echo", "hi"]
  schedule = "*/15 * * * *"
  enabled  = false
  environment = { A = "1" }
}`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("cargoforge_cron_job.r", "enabled", "false"),
					resource.TestCheckResourceAttr("cargoforge_cron_job.r", "region", "eu"),
					resource.TestCheckNoResourceAttr("cargoforge_cron_job.r", "project_id"),
				),
			},
			{
				// Removing command and environment clears them.
				Config: `
resource "cargoforge_cron_job" "r" {
  name     = "report"
  image    = "alpine:3"
  schedule = "*/15 * * * *"
}`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("cargoforge_cron_job.r", "enabled", "true"),
					resource.TestCheckNoResourceAttr("cargoforge_cron_job.r", "command.#"),
					resource.TestCheckNoResourceAttr("cargoforge_cron_job.r", "environment.%"),
					func(*terraform.State) error {
						api.mu.Lock()
						defer api.mu.Unlock()
						for _, env := range api.cronEnv {
							if len(env) != 0 {
								return fmt.Errorf("env not cleared: %v", env)
							}
						}
						return nil
					},
				),
			},
		},
	})
}

func TestAccRateLimitIsRetried(t *testing.T) {
	api := newMockAPI(t)
	api.throttleNext = 2
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{{
			Config: `resource "cargoforge_project" "app" { name = "shop" }`,
			Check: func(*terraform.State) error {
				if n := api.count("POST /projects"); n != 3 {
					return fmt.Errorf("expected 3 POSTs (2 throttled), got %d", n)
				}
				api.mu.Lock()
				defer api.mu.Unlock()
				if len(api.projects) != 1 {
					return fmt.Errorf("expected 1 project, got %d", len(api.projects))
				}
				return nil
			},
		}},
	})
}

func TestAccMissingAPIKey(t *testing.T) {
	newMockAPI(t)
	t.Setenv("CARGOFORGE_API_KEY", "")
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{{
			Config:      `resource "cargoforge_project" "app" { name = "shop" }`,
			ExpectError: regexp.MustCompile(`Missing CargoForge API key`),
		}},
	})
}

func TestAccShortPasswordRejectedBeforeAPI(t *testing.T) {
	api := newMockAPI(t)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{{
			Config: `
resource "cargoforge_access_protection" "a" {
  project_id = "00000000-0000-0000-0000-000000000000"
  username   = "u"
  password   = "short"
}`,
			ExpectError: regexp.MustCompile(`string length must be between 8 and 72`),
		}},
	})
	if n := api.count("PUT"); n != 0 {
		t.Fatalf("expected no API calls, got %d", n)
	}
}

func edgeConfig(edge bool) string {
	return fmt.Sprintf(`
resource "cargoforge_project" "shop" { name = "shop" }

resource "cargoforge_custom_domain" "www" {
  project_id   = cargoforge_project.shop.id
  service_name = "web"
  hostname     = "www.example.com"
  edge         = %t
}
`, edge)
}

func TestAccCustomDomainEdge(t *testing.T) {
	api := newMockAPI(t)
	api.verifyDomains = true
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			{
				Config: edgeConfig(true),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("cargoforge_custom_domain.www", "edge", "true"),
					resource.TestCheckResourceAttr("cargoforge_custom_domain.www", "edge_status", "pending"),
					resource.TestCheckResourceAttr("cargoforge_custom_domain.www", "edge_target_hostname", "edge.cargoforge.app"),
				),
			},
			{Config: edgeConfig(true), PlanOnly: true},
			{
				// Turning it off changes the domain in place.
				Config: edgeConfig(false),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("cargoforge_custom_domain.www", "edge", "false"),
					resource.TestCheckNoResourceAttr("cargoforge_custom_domain.www", "edge_status"),
					func(*terraform.State) error {
						if n := api.count("POST /projects/"); n != 1 { // the domain, created once
							return fmt.Errorf("%d domain creates: the domain was replaced", n)
						}
						return nil
					},
				),
			},
			{ResourceName: "cargoforge_custom_domain.www", ImportState: true, ImportStateVerify: true,
				ImportStateIdFunc: importID("cargoforge_custom_domain.www", "project_id", "id")},
		},
	})
}

func deadManConfig(hours int, checkIn string) string {
	return fmt.Sprintf(`
resource "cargoforge_project" "vault" { name = "vault" }

resource "cargoforge_dead_man_switch" "vault" {
  project_id     = cargoforge_project.vault.id
  interval_hours = %d
  check_in       = %q
}
`, hours, checkIn)
}

func TestAccDeadManSwitch(t *testing.T) {
	api := newMockAPI(t)
	puts := func() int { return api.count("PUT /projects/") }
	var afterCreate int
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			{
				Config: deadManConfig(168, "a"),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("cargoforge_dead_man_switch.vault", "interval_hours", "168"),
					resource.TestCheckResourceAttrSet("cargoforge_dead_man_switch.vault", "deadline"),
					func(*terraform.State) error { afterCreate = puts(); return nil },
				),
			},
			// The same config again: no change, no check-in.
			{Config: deadManConfig(168, "a"), PlanOnly: true},
			// A new check_in value checks in.
			{
				Config: deadManConfig(168, "b"),
				Check: func(*terraform.State) error {
					if puts() <= afterCreate {
						return fmt.Errorf("changing check_in didn't check in")
					}
					return nil
				},
			},
			{Config: deadManConfig(24, "b"),
				Check: resource.TestCheckResourceAttr("cargoforge_dead_man_switch.vault", "interval_hours", "24")},
			// More time needs the passphrase, which Terraform doesn't hold.
			{Config: deadManConfig(168, "b"), ExpectError: regexp.MustCompile(`A longer interval needs the passphrase`)},
			{Config: deadManConfig(24, "b"), PlanOnly: true},
			{ResourceName: "cargoforge_dead_man_switch.vault", ImportState: true, ImportStateVerify: true,
				ImportStateVerifyIgnore: []string{"check_in"}},
		},
	})
}

func TestAccDeadManIntervalRejectedBeforeAPI(t *testing.T) {
	api := newMockAPI(t)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{{
			Config: `
resource "cargoforge_dead_man_switch" "v" {
  project_id     = "00000000-0000-0000-0000-000000000000"
  interval_hours = 12
}`,
			ExpectError: regexp.MustCompile(`must be between 24 and 2160`),
		}},
	})
	if n := api.count("PUT"); n != 0 {
		t.Fatalf("expected no API calls, got %d", n)
	}
}

func TestAccEgressPolicyTurnedOffAndHostsCleared(t *testing.T) {
	newMockAPI(t)
	config := func(extra string) string {
		return fmt.Sprintf(`
resource "cargoforge_project" "app" {
  name = "egress"
%s
}
`, extra)
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			// The invalid value goes first: the post-test destroy reuses the
			// last step's config, so it has to be a valid one.
			{
				Config:      config(`  egress_policy = "closed"`),
				ExpectError: regexp.MustCompile(`value must be one of`),
			},
			{
				Config: config(`  egress_allowed_hosts = ["api.stripe.com", "smtp.resend.com"]`),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("cargoforge_project.app", "egress_policy", "allowlist"),
					resource.TestCheckResourceAttr("cargoforge_project.app", "egress_allowed_hosts.#", "2"),
				),
			},
			{
				Config: config(`  egress_policy = "open"
  egress_allowed_hosts = []`),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("cargoforge_project.app", "egress_policy", "open"),
					resource.TestCheckResourceAttr("cargoforge_project.app", "egress_allowed_hosts.#", "0"),
				),
			},
		},
	})
}
