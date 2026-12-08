package provider

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/cargoforge/terraform-provider-cargoforge/internal/client"
)

// pollInterval is how often a deploy is checked while waiting. Tests
// shorten it.
var pollInterval = 5 * time.Second

var (
	_ resource.Resource                = &deploymentResource{}
	_ resource.ResourceWithModifyPlan  = &deploymentResource{}
	_ resource.ResourceWithImportState = &deploymentResource{}
)

func NewDeploymentResource() resource.Resource { return &deploymentResource{} }

type deploymentResource struct{ client *client.Client }

type deploymentModel struct {
	ID             types.String `tfsdk:"id"`
	ProjectID      types.String `tfsdk:"project_id"`
	ComposeYAML    types.String `tfsdk:"compose_yaml"`
	Triggers       types.Map    `tfsdk:"triggers"`
	WaitForRunning types.Bool   `tfsdk:"wait_for_running"`
	TimeoutSeconds types.Int64  `tfsdk:"timeout_seconds"`
	Version        types.Int64  `tfsdk:"version"`
	ActualState    types.String `tfsdk:"actual_state"`
	Notices        types.List   `tfsdk:"notices"`
	Endpoints      types.List   `tfsdk:"endpoints"`
}

var endpointAttrTypes = map[string]attr.Type{
	"service_name":   types.StringType,
	"hostname":       types.StringType,
	"url":            types.StringType,
	"container_port": types.Int64Type,
	"protocol":       types.StringType,
}

var endpointObjectType = types.ObjectType{AttrTypes: endpointAttrTypes}

func endpointsSchema(description string) schema.ListNestedAttribute {
	return schema.ListNestedAttribute{
		Computed:    true,
		Description: description,
		NestedObject: schema.NestedAttributeObject{
			Attributes: map[string]schema.Attribute{
				"service_name":   schema.StringAttribute{Computed: true, Description: "Compose service name."},
				"hostname":       schema.StringAttribute{Computed: true, Description: "Public hostname."},
				"url":            schema.StringAttribute{Computed: true, Description: "`https://` + hostname."},
				"container_port": schema.Int64Attribute{Computed: true, Description: "The published container port."},
				"protocol":       schema.StringAttribute{Computed: true, Description: "Protocol, such as `http`."},
			},
		},
	}
}

func endpointsValue(eps []client.Endpoint) (types.List, diag.Diagnostics) {
	objs := make([]attr.Value, 0, len(eps))
	var diags diag.Diagnostics
	for _, ep := range eps {
		o, d := types.ObjectValue(endpointAttrTypes, map[string]attr.Value{
			"service_name":   types.StringValue(ep.ServiceName),
			"hostname":       types.StringValue(ep.Hostname),
			"url":            types.StringValue("https://" + ep.Hostname),
			"container_port": types.Int64Value(ep.ContainerPort),
			"protocol":       types.StringValue(ep.Protocol),
		})
		diags.Append(d...)
		objs = append(objs, o)
	}
	l, d := types.ListValue(endpointObjectType, objs)
	diags.Append(d...)
	return l, diags
}

func (r *deploymentResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_deployment"
}

func (r *deploymentResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Deploys a docker-compose.yml to a project. Each change to `compose_yaml` ships a new deployment, " +
			"which replaces the running one. If the deployment is replaced outside Terraform (a deploy from the " +
			"dashboard, CLI or a connected repo), the next apply deploys `compose_yaml` again. Destroying this resource stops the app.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:    true,
				Description: "ID of the current deployment. Changes with each new deployment.",
			},
			"project_id": schema.StringAttribute{
				Required:      true,
				Description:   "Project to deploy to.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"compose_yaml": schema.StringAttribute{
				Required: true,
				Description: "The docker-compose.yml to run, usually `file(\"docker-compose.yml\")`. It's validated during apply " +
					"and refused with the API's errors if it isn't valid. Put secrets in cargoforge_env_var, not here.",
			},
			"triggers": schema.MapAttribute{
				Optional:    true,
				ElementType: types.StringType,
				Description: "Any change to these values ships a new deployment of the same compose file. Project variables " +
					"reach services only on the next deploy, so put something like `sha256(var.secret)` here to redeploy when one changes.",
			},
			"wait_for_running": schema.BoolAttribute{
				Optional: true, Computed: true, Default: booldefault.StaticBool(true),
				Description: "Wait until the deployment is running, and fail the apply if it fails. Default true.",
			},
			"timeout_seconds": schema.Int64Attribute{
				Optional: true, Computed: true, Default: int64default.StaticInt64(900),
				Description: "How long to wait for the deployment to be running. Default 900.",
			},
			"version": schema.Int64Attribute{
				Computed:    true,
				Description: "The project's deployment version number.",
			},
			"actual_state": schema.StringAttribute{
				Computed:    true,
				Description: "What the deployment is doing: `running`, `paused` (idle), `failed`, `degraded` and so on.",
			},
			"notices": schema.ListAttribute{
				Computed:    true,
				ElementType: types.StringType,
				Description: "Parts of the compose file that were accepted but not applied as written.",
			},
			"endpoints": endpointsSchema("Public addresses, one per published port."),
		},
	}
}

func (r *deploymentResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = clientFrom(req.ProviderData, &resp.Diagnostics)
}

// ModifyPlan keeps the computed attributes from state unless a new
// deployment is going to happen.
func (r *deploymentResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.State.Raw.IsNull() || req.Plan.Raw.IsNull() {
		return
	}
	var plan, state deploymentModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !needsDeploy(plan, state) && plan.ProjectID.Equal(state.ProjectID) {
		plan.ID = state.ID
		plan.Version = state.Version
		plan.ActualState = state.ActualState
		plan.Notices = state.Notices
		plan.Endpoints = state.Endpoints
		resp.Diagnostics.Append(resp.Plan.Set(ctx, plan)...)
	}
}

func (r *deploymentResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan deploymentModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	r.deploy(ctx, &plan, &resp.Diagnostics)
	if plan.ID.IsUnknown() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

func (r *deploymentResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state deploymentModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !needsDeploy(plan, state) {
		// Only wait_for_running or timeout_seconds changed.
		resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
		return
	}
	r.deploy(ctx, &plan, &resp.Diagnostics)
	if plan.ID.IsUnknown() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

// needsDeploy reports whether going from state to plan ships a new deployment.
func needsDeploy(plan, state deploymentModel) bool {
	return !plan.ComposeYAML.Equal(state.ComposeYAML) || !plan.Triggers.Equal(state.Triggers)
}

// deploy validates, deploys and (optionally) waits. On return plan.ID is
// known if a deployment was made, even if waiting for it failed.
func (r *deploymentResource) deploy(ctx context.Context, plan *deploymentModel, diags *diag.Diagnostics) {
	projectID := plan.ProjectID.ValueString()
	compose := plan.ComposeYAML.ValueString()

	v, err := r.client.ValidateCompose(ctx, projectID, compose)
	if err != nil {
		diags.AddError("Validating compose file failed", err.Error())
		return
	}
	if !v.Valid {
		diags.AddAttributeError(path.Root("compose_yaml"), "Compose file isn't valid", strings.Join(v.Errors, "\n"))
		return
	}
	notices, d := types.ListValueFrom(ctx, types.StringType, nonNil(v.Notices))
	diags.Append(d...)
	if v.Changes != nil {
		for _, warning := range v.Changes.VolumeWarnings {
			diags.AddWarning("Data from the live version won't carry over", warning)
		}
	}

	dep, err := r.client.CreateDeployment(ctx, projectID, compose, client.NewIdempotencyKey())
	if err != nil {
		diags.AddError("Deploying failed", err.Error())
		return
	}
	plan.ID = types.StringValue(dep.ID)
	plan.Version = types.Int64Value(dep.Version)
	plan.ActualState = types.StringValue(dep.ActualState)
	plan.Notices = notices
	plan.Endpoints = types.ListValueMust(endpointObjectType, nil)

	if plan.WaitForRunning.ValueBool() {
		dep, err = r.wait(ctx, projectID, dep.ID, time.Duration(plan.TimeoutSeconds.ValueInt64())*time.Second)
		if dep != nil {
			plan.ActualState = types.StringValue(dep.ActualState)
		}
		if err != nil {
			diags.AddError("Deployment didn't start", err.Error())
			// Keep going: the endpoints are still worth saving.
		} else if dep.ActualState == "degraded" {
			diags.AddWarning("Deployment is degraded", deref(dep.DegradedReason))
		}
	}

	eps, err := r.client.ListEndpoints(ctx, projectID)
	if err != nil {
		diags.AddWarning("Reading endpoints failed", err.Error())
		return
	}
	l, d := endpointsValue(eps)
	diags.Append(d...)
	plan.Endpoints = l
}

func (r *deploymentResource) wait(ctx context.Context, projectID, id string, timeout time.Duration) (*client.Deployment, error) {
	deadline := time.Now().Add(timeout)
	for {
		dep, err := r.client.GetDeployment(ctx, projectID, id)
		if err != nil {
			return nil, err
		}
		switch dep.ActualState {
		case "running", "degraded":
			return dep, nil
		case "failed":
			reason := deref(dep.LastError)
			if reason == "" {
				reason = deref(dep.LastFailure)
			}
			return dep, fmt.Errorf("deployment %s failed: %s", id, reason)
		}
		if time.Now().After(deadline) {
			return dep, fmt.Errorf("deployment %s was still %q after %s; raise timeout_seconds or set wait_for_running = false",
				id, dep.ActualState, timeout)
		}
		select {
		case <-ctx.Done():
			return dep, ctx.Err()
		case <-time.After(pollInterval):
		}
	}
}

func (r *deploymentResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state deploymentModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	projectID := state.ProjectID.ValueString()
	dep, err := r.client.GetDeployment(ctx, projectID, state.ID.ValueString())
	if client.IsNotFound(err) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Reading deployment failed", err.Error())
		return
	}
	// Replaced outside Terraform (a deploy from the dashboard, CLI or a
	// connected repo): forget it so the next apply deploys compose_yaml
	// again. A deployment that's only stopped, paused or parked is left as
	// it is; actual_state shows that.
	if dep.DesiredState == "deleted" {
		resp.State.RemoveResource(ctx)
		return
	}
	all, err := r.client.ListDeployments(ctx, projectID)
	if err != nil {
		resp.Diagnostics.AddError("Listing deployments failed", err.Error())
		return
	}
	for _, other := range all {
		if other.Version > dep.Version {
			resp.State.RemoveResource(ctx)
			return
		}
	}
	state.Version = types.Int64Value(dep.Version)
	state.ActualState = types.StringValue(dep.ActualState)

	if state.ComposeYAML.IsNull() {
		// Just imported: take the submitted file.
		c, err := r.client.GetDeploymentCompose(ctx, projectID, dep.ID)
		if err != nil {
			resp.Diagnostics.AddError("Reading deployment's compose file failed", err.Error())
			return
		}
		state.ComposeYAML = stringPtrOrNull(c.SubmittedYAML)
		state.Triggers = types.MapNull(types.StringType)
		state.WaitForRunning = types.BoolValue(true)
		state.TimeoutSeconds = types.Int64Value(900)
		state.Notices = types.ListValueMust(types.StringType, nil)
	}

	eps, err := r.client.ListEndpoints(ctx, projectID)
	if err != nil {
		resp.Diagnostics.AddError("Reading endpoints failed", err.Error())
		return
	}
	l, d := endpointsValue(eps)
	resp.Diagnostics.Append(d...)
	state.Endpoints = l
	resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
}

func (r *deploymentResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state deploymentModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	_, err := r.client.StopDeployment(ctx, state.ProjectID.ValueString(), state.ID.ValueString())
	if err != nil && !client.IsNotFound(err) && !client.IsConflict(err) {
		resp.Diagnostics.AddError("Stopping deployment failed", err.Error())
	}
}

// ImportState takes "<project_id>/<deployment_id>".
func (r *deploymentResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	parts, err := splitID(req.ID, 2, "<project_id>/<deployment_id>")
	if err != nil {
		resp.Diagnostics.AddError("Invalid import ID", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("project_id"), parts[0])...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), parts[1])...)
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
