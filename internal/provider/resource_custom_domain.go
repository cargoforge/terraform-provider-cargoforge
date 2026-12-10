package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/diag"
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
	_ resource.Resource                = &customDomainResource{}
	_ resource.ResourceWithImportState = &customDomainResource{}
)

func NewCustomDomainResource() resource.Resource { return &customDomainResource{} }

type customDomainResource struct{ client *client.Client }

type customDomainModel struct {
	ID                          types.String `tfsdk:"id"`
	ProjectID                   types.String `tfsdk:"project_id"`
	ServiceName                 types.String `tfsdk:"service_name"`
	Hostname                    types.String `tfsdk:"hostname"`
	TargetHostname              types.String `tfsdk:"target_hostname"`
	AcmeChallengeRecordName     types.String `tfsdk:"acme_challenge_record_name"`
	AcmeChallengeTargetHostname types.String `tfsdk:"acme_challenge_target_hostname"`
	Verified                    types.Bool   `tfsdk:"verified"`
	Edge                        types.Bool   `tfsdk:"edge"`
	EdgeStatus                  types.String `tfsdk:"edge_status"`
	EdgeTargetHostname          types.String `tfsdk:"edge_target_hostname"`
}

func (r *customDomainResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_custom_domain"
}

func (r *customDomainResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	keep := []planmodifier.String{stringplanmodifier.UseStateForUnknown()}
	replace := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	resp.Schema = schema.Schema{
		Description: "Serves one of a project's services on your own hostname. Point a CNAME from `hostname` to " +
			"`target_hostname` (and, when set, from `acme_challenge_record_name` to `acme_challenge_target_hostname`); " +
			"CargoForge checks it and gets a certificate.",
		Attributes: map[string]schema.Attribute{
			"id":           schema.StringAttribute{Computed: true, Description: "Custom domain ID.", PlanModifiers: keep},
			"project_id":   schema.StringAttribute{Required: true, Description: "Project.", PlanModifiers: replace},
			"service_name": schema.StringAttribute{Required: true, Description: "Compose service to serve.", PlanModifiers: replace},
			"hostname":     schema.StringAttribute{Required: true, Description: "Your hostname, such as `app.example.com`.", PlanModifiers: replace},
			"target_hostname": schema.StringAttribute{
				Computed: true, PlanModifiers: keep,
				Description: "What `hostname` must be a CNAME to.",
			},
			"acme_challenge_record_name": schema.StringAttribute{
				Computed: true, PlanModifiers: keep,
				Description: "Name of the CNAME record that lets CargoForge get a certificate by DNS, when needed. Null otherwise.",
			},
			"acme_challenge_target_hostname": schema.StringAttribute{
				Computed: true, PlanModifiers: keep,
				Description: "What `acme_challenge_record_name` must be a CNAME to.",
			},
			"verified": schema.BoolAttribute{
				Computed:    true,
				Description: "Whether CargoForge has seen the CNAME yet.",
			},
			"edge": schema.BoolAttribute{
				Optional: true, Computed: true, Default: booldefault.StaticBool(false),
				Description: "Serve the domain through Cloudflare (the Edge domain add-on, $1 a month per domain on the " +
					"Cargo plan, while it's rolling out only on accounts that have it). It can only be turned on once the " +
					"domain is verified: until then apply leaves it off with a warning, and a later apply turns it on. " +
					"Once on, point the CNAME at `edge_target_hostname` instead.",
			},
			"edge_status": schema.StringAttribute{
				Computed:    true,
				Description: "Edge state: null (off), `pending`, `active` or `leaving` (turned off, waiting for the CNAME to move back).",
			},
			"edge_target_hostname": schema.StringAttribute{
				Computed:    true,
				Description: "With `edge` on: what `hostname` must be a CNAME to (DNS only).",
			},
		},
	}
}

func (r *customDomainResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = clientFrom(req.ProviderData, &resp.Diagnostics)
}

func (m *customDomainModel) fill(d *client.CustomDomain) {
	m.ID = types.StringValue(d.ID)
	m.ProjectID = types.StringValue(d.ProjectID)
	m.ServiceName = types.StringValue(d.ServiceName)
	m.Hostname = types.StringValue(d.Hostname)
	m.TargetHostname = types.StringValue(d.TargetHostname)
	m.AcmeChallengeRecordName = stringPtrOrNull(d.AcmeChallengeRecordName)
	m.AcmeChallengeTargetHostname = stringPtrOrNull(d.AcmeChallengeTargetHostname)
	m.Verified = types.BoolValue(d.VerifiedAt != nil)
	m.Edge = types.BoolValue(d.EdgeOn())
	m.EdgeStatus = stringPtrOrNull(d.EdgeStatus)
	m.EdgeTargetHostname = stringPtrOrNull(d.EdgeTargetHostname)
}

// applyEdge turns Edge on or off to match want. A domain that isn't verified
// yet can't have Edge: that's a warning, not an error, so the domain itself
// is still created and a later apply turns Edge on.
func (r *customDomainResource) applyEdge(ctx context.Context, d *client.CustomDomain, want bool, diags *diag.Diagnostics) *client.CustomDomain {
	if d.EdgeOn() == want {
		return d
	}
	if want && d.VerifiedAt == nil {
		diags.AddWarning("Edge not turned on yet",
			d.Hostname+" isn't verified yet, so Edge stays off for now. Add the CNAME, and once the domain is "+
				"verified, run terraform apply again to turn Edge on.")
		return d
	}
	updated, err := r.client.SetCustomDomainEdge(ctx, d.ProjectID, d.ID, want)
	if err != nil {
		diags.AddError("Turning Edge "+map[bool]string{true: "on", false: "off"}[want]+" failed", err.Error())
		return d
	}
	return updated
}

func (r *customDomainResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan customDomainModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	d, err := r.client.CreateCustomDomain(ctx, plan.ProjectID.ValueString(), plan.ServiceName.ValueString(), plan.Hostname.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Adding custom domain failed", err.Error())
		return
	}
	d = r.applyEdge(ctx, d, plan.Edge.ValueBool(), &resp.Diagnostics)
	plan.fill(d)
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

func (r *customDomainResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state customDomainModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	domains, err := r.client.ListCustomDomains(ctx, state.ProjectID.ValueString())
	if client.IsNotFound(err) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Reading custom domains failed", err.Error())
		return
	}
	for i := range domains {
		if domains[i].ID == state.ID.ValueString() {
			state.fill(&domains[i])
			resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
			return
		}
	}
	resp.State.RemoveResource(ctx)
}

// Update only changes `edge`: every other argument forces a new domain.
func (r *customDomainResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state customDomainModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	domains, err := r.client.ListCustomDomains(ctx, state.ProjectID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Reading custom domains failed", err.Error())
		return
	}
	for i := range domains {
		if domains[i].ID == state.ID.ValueString() {
			d := r.applyEdge(ctx, &domains[i], plan.Edge.ValueBool(), &resp.Diagnostics)
			if resp.Diagnostics.HasError() {
				return
			}
			plan.fill(d)
			resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
			return
		}
	}
	resp.Diagnostics.AddError("Custom domain not found", "It was removed outside Terraform; apply again to add it back.")
}

func (r *customDomainResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state customDomainModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	err := r.client.DeleteCustomDomain(ctx, state.ProjectID.ValueString(), state.ID.ValueString())
	if err != nil && !client.IsNotFound(err) {
		resp.Diagnostics.AddError("Removing custom domain failed", err.Error())
	}
}

// ImportState takes "<project_id>/<custom_domain_id>".
func (r *customDomainResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	parts, err := splitID(req.ID, 2, "<project_id>/<custom_domain_id>")
	if err != nil {
		resp.Diagnostics.AddError("Invalid import ID", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("project_id"), parts[0])...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), parts[1])...)
}
