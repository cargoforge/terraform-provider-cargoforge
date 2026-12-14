package provider

import (
	"context"
	"errors"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/cargoforge/terraform-provider-cargoforge/internal/client"
)

var (
	_ resource.Resource                = &deadManSwitchResource{}
	_ resource.ResourceWithImportState = &deadManSwitchResource{}
)

func NewDeadManSwitchResource() resource.Resource { return &deadManSwitchResource{} }

type deadManSwitchResource struct{ client *client.Client }

type deadManSwitchModel struct {
	ID            types.String `tfsdk:"id"`
	ProjectID     types.String `tfsdk:"project_id"`
	IntervalHours types.Int64  `tfsdk:"interval_hours"`
	CheckIn       types.String `tfsdk:"check_in"`
	Deadline      types.String `tfsdk:"deadline"`
}

func (r *deadManSwitchResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_dead_man_switch"
}

func (r *deadManSwitchResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "The dead-man switch of an encrypted project: if nobody checks in within interval_hours, the project is " +
			"stopped and its volumes are closed, and only its passphrase or recovery key opens it again (nobody at " +
			"CargoForge can). Creating or changing it checks in; so does any change to check_in. A longer interval, or turning it off, " +
			"needs the passphrase, which Terraform doesn't hold: do those in the dashboard or the CLI. Destroying it only " +
			"removes it from Terraform's state.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "Same as project_id.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"project_id": schema.StringAttribute{
				Required:      true,
				Description:   "The encrypted project.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"interval_hours": schema.Int64Attribute{
				Required:    true,
				Description: "How long it waits for a check-in, in hours: 24 (1 day) to 2160 (90 days).",
				Validators:  []validator.Int64{int64validator.Between(24, 2160)},
			},
			"check_in": schema.StringAttribute{
				Optional: true,
				Description: "Any value: each change checks in. Set it to timestamp() to check in on every apply, " +
					"or leave it out to check in only when the switch is created or changed.",
			},
			"deadline": schema.StringAttribute{
				Computed:    true,
				Description: "When the project locks unless someone checks in (RFC 3339). Empty while it's locked.",
			},
		},
	}
}

func (r *deadManSwitchResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = clientFrom(req.ProviderData, &resp.Diagnostics)
}

func (r *deadManSwitchResource) put(ctx context.Context, plan *deadManSwitchModel) error {
	hours := plan.IntervalHours.ValueInt64()
	enc, err := r.client.SetDeadManSwitch(ctx, plan.ProjectID.ValueString(), &hours)
	if err != nil {
		return err
	}
	plan.ID = plan.ProjectID
	plan.Deadline = stringPtrOrNull(enc.DeadManDeadline)
	return nil
}

func (r *deadManSwitchResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan deadManSwitchModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.put(ctx, &plan); err != nil {
		resp.Diagnostics.AddError("Turning on the dead-man switch failed", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

func (r *deadManSwitchResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state deadManSwitchModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	enc, err := r.client.GetEncryption(ctx, state.ProjectID.ValueString())
	if client.IsNotFound(err) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Reading the dead-man switch failed", err.Error())
		return
	}
	if enc.DeadManIntervalHours == nil {
		resp.State.RemoveResource(ctx)
		return
	}
	state.IntervalHours = types.Int64Value(*enc.DeadManIntervalHours)
	state.Deadline = stringPtrOrNull(enc.DeadManDeadline)
	resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
}

func (r *deadManSwitchResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan deadManSwitchModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// Setting the interval again checks in, changed or not.
	if err := r.put(ctx, &plan); err != nil {
		if needsPassphrase(err) {
			resp.Diagnostics.AddError("A longer interval needs the passphrase",
				"Giving the dead-man switch more time needs the project's passphrase or recovery key, which Terraform "+
					"doesn't hold. Change it in the dashboard or with `cargoforge dead-man on <interval>`, then set "+
					"interval_hours to match. ("+err.Error()+")")
			return
		}
		resp.Diagnostics.AddError("Changing the dead-man switch failed", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

// needsPassphrase: the API refused to weaken the switch without proof.
func needsPassphrase(err error) bool {
	var apiErr *client.APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	return apiErr.Code == "proof_required" || apiErr.Code == "no_verifier"
}

func (r *deadManSwitchResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state deadManSwitchModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	_, err := r.client.SetDeadManSwitch(ctx, state.ProjectID.ValueString(), nil)
	if needsPassphrase(err) {
		// Turning it off needs the passphrase: Terraform lets go of it, and
		// it stays on.
		resp.Diagnostics.AddWarning("The dead-man switch is still on",
			"Turning it off needs the project's passphrase or recovery key, which Terraform doesn't hold, so it was "+
				"only removed from Terraform's state. Turn it off in the dashboard or with `cargoforge dead-man off`.")
		return
	}
	if err != nil && !client.IsNotFound(err) {
		resp.Diagnostics.AddError("Turning off the dead-man switch failed", err.Error())
	}
}

// ImportState takes the project ID.
func (r *deadManSwitchResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("project_id"), req.ID)...)
}
