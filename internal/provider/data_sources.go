package provider

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework-validators/datasourcevalidator"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/cargoforge/terraform-provider-cargoforge/internal/client"
)

// --- cargoforge_project -----------------------------------------------------

var (
	_ datasource.DataSource                     = &projectDataSource{}
	_ datasource.DataSourceWithConfigValidators = &projectDataSource{}
)

func NewProjectDataSource() datasource.DataSource { return &projectDataSource{} }

type projectDataSource struct{ client *client.Client }

type projectDataModel struct {
	ID                types.String `tfsdk:"id"`
	Name              types.String `tfsdk:"name"`
	Status            types.String `tfsdk:"status"`
	PreferredRegion   types.String `tfsdk:"preferred_region"`
	PreferredLocation types.String `tfsdk:"preferred_location"`
	AlwaysOn          types.Bool   `tfsdk:"always_on"`
	AccessProtected   types.Bool   `tfsdk:"access_protected"`
}

func (d *projectDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_project"
}

func (d *projectDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Looks up an existing project by ID or name.",
		Attributes: map[string]schema.Attribute{
			"id":                 schema.StringAttribute{Optional: true, Computed: true, Description: "Project ID."},
			"name":               schema.StringAttribute{Optional: true, Computed: true, Description: "Project name."},
			"status":             schema.StringAttribute{Computed: true, Description: "Project status."},
			"preferred_region":   schema.StringAttribute{Computed: true, Description: "Region."},
			"preferred_location": schema.StringAttribute{Computed: true, Description: "Location in the region."},
			"always_on":          schema.BoolAttribute{Computed: true, Description: "Never paused when idle."},
			"access_protected":   schema.BoolAttribute{Computed: true, Description: "Visitors are asked for a password."},
		},
	}
}

func (d *projectDataSource) ConfigValidators(context.Context) []datasource.ConfigValidator {
	return []datasource.ConfigValidator{
		datasourcevalidator.ExactlyOneOf(path.MatchRoot("id"), path.MatchRoot("name")),
	}
}

func (d *projectDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.client = clientFrom(req.ProviderData, &resp.Diagnostics)
}

func (d *projectDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var cfg projectDataModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var p *client.Project
	if !cfg.ID.IsNull() {
		var err error
		p, err = d.client.GetProject(ctx, cfg.ID.ValueString())
		if err != nil {
			resp.Diagnostics.AddError("Reading project failed", err.Error())
			return
		}
	} else {
		all, err := d.client.ListProjects(ctx)
		if err != nil {
			resp.Diagnostics.AddError("Listing projects failed", err.Error())
			return
		}
		for i := range all {
			if all[i].Name == cfg.Name.ValueString() {
				p = &all[i]
				break
			}
		}
		if p == nil {
			resp.Diagnostics.AddError("Project not found", fmt.Sprintf("No project named %q.", cfg.Name.ValueString()))
			return
		}
	}
	state := projectDataModel{
		ID:                types.StringValue(p.ID),
		Name:              types.StringValue(p.Name),
		Status:            types.StringValue(p.Status),
		PreferredRegion:   stringPtrOrNull(p.PreferredRegion),
		PreferredLocation: stringPtrOrNull(p.PreferredLocation),
		AlwaysOn:          types.BoolValue(p.AlwaysOn),
		AccessProtected:   types.BoolValue(p.AccessProtected),
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
}

// --- cargoforge_endpoints ---------------------------------------------------

var _ datasource.DataSource = &endpointsDataSource{}

func NewEndpointsDataSource() datasource.DataSource { return &endpointsDataSource{} }

type endpointsDataSource struct{ client *client.Client }

type endpointsDataModel struct {
	ProjectID types.String `tfsdk:"project_id"`
	Endpoints types.List   `tfsdk:"endpoints"`
}

func (d *endpointsDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_endpoints"
}

func (d *endpointsDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "A project's public addresses, one per published port.",
		Attributes: map[string]schema.Attribute{
			"project_id": schema.StringAttribute{Required: true, Description: "Project ID."},
			"endpoints": schema.ListNestedAttribute{
				Computed:    true,
				Description: "Public addresses.",
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"service_name":   schema.StringAttribute{Computed: true, Description: "Compose service name."},
						"hostname":       schema.StringAttribute{Computed: true, Description: "Public hostname."},
						"url":            schema.StringAttribute{Computed: true, Description: "`https://` + hostname."},
						"container_port": schema.Int64Attribute{Computed: true, Description: "The published container port."},
						"protocol":       schema.StringAttribute{Computed: true, Description: "Protocol, such as `http`."},
					},
				},
			},
		},
	}
}

func (d *endpointsDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.client = clientFrom(req.ProviderData, &resp.Diagnostics)
}

func (d *endpointsDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var cfg endpointsDataModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	eps, err := d.client.ListEndpoints(ctx, cfg.ProjectID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Reading endpoints failed", err.Error())
		return
	}
	l, diags := endpointsValue(eps)
	resp.Diagnostics.Append(diags...)
	cfg.Endpoints = l
	resp.Diagnostics.Append(resp.State.Set(ctx, cfg)...)
}
