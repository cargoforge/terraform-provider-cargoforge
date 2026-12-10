// Package provider is the CargoForge Terraform provider, built on the
// Terraform Plugin Framework.
package provider

import (
	"context"
	"os"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/cargoforge/terraform-provider-cargoforge/internal/client"
)

var _ provider.Provider = &cargoforgeProvider{}

type cargoforgeProvider struct {
	version string
}

type providerModel struct {
	APIKey  types.String `tfsdk:"api_key"`
	BaseURL types.String `tfsdk:"base_url"`
}

// New returns a constructor for the provider at the given version.
func New(version string) func() provider.Provider {
	return func() provider.Provider {
		return &cargoforgeProvider{version: version}
	}
}

func (p *cargoforgeProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "cargoforge"
	resp.Version = p.version
}

func (p *cargoforgeProvider) Schema(_ context.Context, _ provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manage CargoForge projects, deployments, environment variables, cron jobs, custom domains and password protection. " +
			"Uses the CargoForge REST API, which needs the Cargo plan.",
		Attributes: map[string]schema.Attribute{
			"api_key": schema.StringAttribute{
				Description: "A CargoForge API key (dashboard, API Keys). Defaults to the CARGOFORGE_API_KEY environment variable. " +
					"A Deploy-scope key can do everything except delete a project; use Full access if Terraform should destroy projects.",
				Optional:  true,
				Sensitive: true,
			},
			"base_url": schema.StringAttribute{
				Description: "API base URL. Defaults to CARGOFORGE_API_URL, then https://api.cargoforge.dev.",
				Optional:    true,
			},
		},
	}
}

func (p *cargoforgeProvider) Configure(ctx context.Context, req provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	var cfg providerModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if cfg.APIKey.IsUnknown() || cfg.BaseURL.IsUnknown() {
		resp.Diagnostics.AddError("Provider configuration not known yet",
			"api_key and base_url must be known when the plan is made.")
		return
	}

	apiKey := os.Getenv("CARGOFORGE_API_KEY")
	if !cfg.APIKey.IsNull() {
		apiKey = cfg.APIKey.ValueString()
	}
	baseURL := os.Getenv("CARGOFORGE_API_URL")
	if !cfg.BaseURL.IsNull() {
		baseURL = cfg.BaseURL.ValueString()
	}
	if apiKey == "" {
		resp.Diagnostics.AddAttributeError(path.Root("api_key"), "Missing CargoForge API key",
			"Set api_key in the provider block or the CARGOFORGE_API_KEY environment variable. "+
				"Create a key in the dashboard under API Keys.")
		return
	}

	if baseURL != "" {
		if err := client.CheckURL(baseURL); err != nil {
			resp.Diagnostics.AddAttributeError(path.Root("base_url"), "Unsafe CargoForge API address", err.Error())
			return
		}
	}

	c := client.New(baseURL, apiKey, "terraform-provider-cargoforge/"+p.version)
	resp.ResourceData = c
	resp.DataSourceData = c
}

func (p *cargoforgeProvider) Resources(_ context.Context) []func() resource.Resource {
	return []func() resource.Resource{
		NewProjectResource,
		NewDeploymentResource,
		NewEnvVarResource,
		NewCronJobResource,
		NewCustomDomainResource,
		NewAccessProtectionResource,
		NewDeadManSwitchResource,
	}
}

func (p *cargoforgeProvider) DataSources(_ context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{
		NewProjectDataSource,
		NewEndpointsDataSource,
	}
}
