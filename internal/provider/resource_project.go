package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/cargoforge/terraform-provider-cargoforge/internal/client"
)

var (
	_ resource.Resource                = &projectResource{}
	_ resource.ResourceWithImportState = &projectResource{}
)

func NewProjectResource() resource.Resource { return &projectResource{} }

type projectResource struct{ client *client.Client }

type projectModel struct {
	ID                  types.String `tfsdk:"id"`
	Name                types.String `tfsdk:"name"`
	PreferredRegion     types.String `tfsdk:"preferred_region"`
	PreferredLocation   types.String `tfsdk:"preferred_location"`
	AlwaysOn            types.Bool   `tfsdk:"always_on"`
	BlockCrawlersOnWake types.Bool   `tfsdk:"block_crawlers_on_wake"`
	BrowserOnlyWake     types.Bool   `tfsdk:"browser_only_wake"`
	Status              types.String `tfsdk:"status"`
	AccessProtected     types.Bool   `tfsdk:"access_protected"`
}

func (r *projectResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_project"
}

func (r *projectResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "A CargoForge project: a home for one docker-compose app. Deleting it removes every deployment in it " +
			"and needs a Full access API key.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "Project ID.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"name": schema.StringAttribute{
				Required:    true,
				Description: "Project name. Part of each service's public hostname.",
			},
			"preferred_region": schema.StringAttribute{
				Optional: true, Computed: true,
				Description: "Region to run in, such as `eu`. Changing it makes a new project. Unset: anywhere.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplaceIfConfigured(), stringplanmodifier.UseStateForUnknown(),
				},
			},
			"preferred_location": schema.StringAttribute{
				Optional: true, Computed: true,
				Description: "A location inside preferred_region. Changing it makes a new project.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplaceIfConfigured(), stringplanmodifier.UseStateForUnknown(),
				},
			},
			"always_on": schema.BoolAttribute{
				Optional: true, Computed: true, Default: booldefault.StaticBool(false),
				Description: "Never pause the project when it's idle (Cargo plan).",
			},
			"block_crawlers_on_wake": schema.BoolAttribute{
				Optional: true, Computed: true, Default: booldefault.StaticBool(false),
				Description: "Don't let known crawlers wake a paused project.",
			},
			"browser_only_wake": schema.BoolAttribute{
				Optional: true, Computed: true, Default: booldefault.StaticBool(false),
				Description: "Only let browser requests wake a paused project.",
			},
			"status": schema.StringAttribute{
				Computed:    true,
				Description: "Project status, such as `active` or `parked`.",
			},
			"access_protected": schema.BoolAttribute{
				Computed:    true,
				Description: "Whether visitors are asked for a password (see cargoforge_access_protection).",
			},
		},
	}
}

func (r *projectResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = clientFrom(req.ProviderData, &resp.Diagnostics)
}

func (m *projectModel) fill(p *client.Project) {
	m.ID = types.StringValue(p.ID)
	m.Name = types.StringValue(p.Name)
	m.PreferredRegion = stringPtrOrNull(p.PreferredRegion)
	m.PreferredLocation = stringPtrOrNull(p.PreferredLocation)
	m.AlwaysOn = types.BoolValue(p.AlwaysOn)
	m.BlockCrawlersOnWake = types.BoolValue(p.BlockCrawlersOnWake)
	m.BrowserOnlyWake = types.BoolValue(p.BrowserOnlyWake)
	m.Status = types.StringValue(p.Status)
	m.AccessProtected = types.BoolValue(p.AccessProtected)
}

func (r *projectResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan projectModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	p, err := r.client.CreateProject(ctx, client.ProjectCreate{
		Name:              plan.Name.ValueString(),
		PreferredRegion:   optString(plan.PreferredRegion),
		PreferredLocation: optString(plan.PreferredLocation),
	}, client.NewIdempotencyKey())
	if err != nil {
		resp.Diagnostics.AddError("Creating project failed", err.Error())
		return
	}
	// Save the ID right away so a failure below doesn't orphan the project.
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), p.ID)...)

	// The wake settings are only taken on update.
	upd := client.ProjectUpdate{}
	changed := false
	if plan.AlwaysOn.ValueBool() != p.AlwaysOn {
		upd.AlwaysOn, changed = plan.AlwaysOn.ValueBoolPointer(), true
	}
	if plan.BlockCrawlersOnWake.ValueBool() != p.BlockCrawlersOnWake {
		upd.BlockCrawlersOnWake, changed = plan.BlockCrawlersOnWake.ValueBoolPointer(), true
	}
	if plan.BrowserOnlyWake.ValueBool() != p.BrowserOnlyWake {
		upd.BrowserOnlyWake, changed = plan.BrowserOnlyWake.ValueBoolPointer(), true
	}
	if changed {
		p, err = r.client.UpdateProject(ctx, p.ID, upd)
		if err != nil {
			resp.Diagnostics.AddError("Updating new project's settings failed", err.Error())
			return
		}
	}
	plan.fill(p)
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

func (r *projectResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state projectModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	p, err := r.client.GetProject(ctx, state.ID.ValueString())
	if client.IsNotFound(err) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Reading project failed", err.Error())
		return
	}
	state.fill(p)
	resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
}

func (r *projectResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state projectModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	upd := client.ProjectUpdate{}
	if !plan.Name.Equal(state.Name) {
		upd.Name = plan.Name.ValueStringPointer()
	}
	if !plan.AlwaysOn.Equal(state.AlwaysOn) {
		upd.AlwaysOn = plan.AlwaysOn.ValueBoolPointer()
	}
	if !plan.BlockCrawlersOnWake.Equal(state.BlockCrawlersOnWake) {
		upd.BlockCrawlersOnWake = plan.BlockCrawlersOnWake.ValueBoolPointer()
	}
	if !plan.BrowserOnlyWake.Equal(state.BrowserOnlyWake) {
		upd.BrowserOnlyWake = plan.BrowserOnlyWake.ValueBoolPointer()
	}
	p, err := r.client.UpdateProject(ctx, state.ID.ValueString(), upd)
	if err != nil {
		resp.Diagnostics.AddError("Updating project failed", err.Error())
		return
	}
	plan.ID = state.ID
	plan.fill(p)
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

func (r *projectResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state projectModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	err := r.client.DeleteProject(ctx, state.ID.ValueString())
	if err != nil && !client.IsNotFound(err) {
		resp.Diagnostics.AddError("Deleting project failed", err.Error())
	}
}

func (r *projectResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}
