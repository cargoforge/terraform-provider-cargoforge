package provider

import (
	"context"
	"sort"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/float64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/cargoforge/terraform-provider-cargoforge/internal/client"
)

var (
	_ resource.Resource                = &cronJobResource{}
	_ resource.ResourceWithImportState = &cronJobResource{}
)

func NewCronJobResource() resource.Resource { return &cronJobResource{} }

type cronJobResource struct{ client *client.Client }

type cronJobModel struct {
	ID             types.String  `tfsdk:"id"`
	Name           types.String  `tfsdk:"name"`
	ProjectID      types.String  `tfsdk:"project_id"`
	Image          types.String  `tfsdk:"image"`
	Command        types.List    `tfsdk:"command"`
	Schedule       types.String  `tfsdk:"schedule"`
	Timezone       types.String  `tfsdk:"timezone"`
	CPULimit       types.Float64 `tfsdk:"cpu_limit"`
	MemoryLimitMB  types.Int64   `tfsdk:"memory_limit_mb"`
	TimeoutSeconds types.Int64   `tfsdk:"timeout_seconds"`
	Environment    types.Map     `tfsdk:"environment"`
	Region         types.String  `tfsdk:"region"`
	Enabled        types.Bool    `tfsdk:"enabled"`
	NextRunAt      types.String  `tfsdk:"next_run_at"`
}

func (r *cronJobResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_cron_job"
}

func (r *cronJobResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	replace := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	resp.Schema = schema.Schema{
		Description: "A container that runs on a schedule and exits: a backup, a report, a sync. Billed only while it runs. " +
			"Jobs defined in a compose file are managed by that file, not by this resource.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed: true, Description: "Cron job ID.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"name": schema.StringAttribute{
				Required: true, PlanModifiers: replace,
				Description: "Job name, up to 63 characters. Changing it makes a new job.",
			},
			"project_id": schema.StringAttribute{
				Optional: true, PlanModifiers: replace,
				Description: "Run inside this project, on its network and with its environment variables. Unset: on its own.",
			},
			"image": schema.StringAttribute{Required: true, Description: "Image to run."},
			"command": schema.ListAttribute{
				Optional: true, ElementType: types.StringType,
				Description: "Command and arguments. Unset: the image's own.",
			},
			"schedule": schema.StringAttribute{
				Required:    true,
				Description: "Cron expression, such as `0 3 * * *`.",
			},
			"timezone": schema.StringAttribute{
				Optional: true, Computed: true, Default: stringdefault.StaticString("UTC"),
				Description: "IANA time zone the schedule is in. Default UTC.",
			},
			"cpu_limit": schema.Float64Attribute{
				Optional: true, Computed: true, Default: float64default.StaticFloat64(0.5),
				Description: "vCPUs. Default 0.5.",
			},
			"memory_limit_mb": schema.Int64Attribute{
				Optional: true, Computed: true, Default: int64default.StaticInt64(512),
				Description: "Memory in MB. Default 512.",
			},
			"timeout_seconds": schema.Int64Attribute{
				Optional: true, Computed: true, Default: int64default.StaticInt64(1800),
				Description: "A run is stopped after this long. 10 to 21600, default 1800.",
				Validators:  []validator.Int64{int64validator.Between(10, 21600)},
			},
			"environment": schema.MapAttribute{
				Optional: true, Sensitive: true, ElementType: types.StringType,
				Description: "Variables for the job, stored encrypted. Values can't be read back, so only a changed set of names is noticed.",
			},
			"region": schema.StringAttribute{
				Optional: true, Computed: true, PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplaceIfConfigured(), stringplanmodifier.UseStateForUnknown()},
				Description: "Region to run in (a job in a project runs in the project's region).",
			},
			"enabled": schema.BoolAttribute{
				Optional: true, Computed: true, Default: booldefault.StaticBool(true),
				Description: "Whether the schedule is on. Default true.",
			},
			"next_run_at": schema.StringAttribute{
				Computed: true, Description: "When it runs next (RFC 3339), if enabled.",
			},
		},
	}
}

func (r *cronJobResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = clientFrom(req.ProviderData, &resp.Diagnostics)
}

func (m *cronJobModel) fill(ctx context.Context, j *client.CronJob) {
	m.ID = types.StringValue(j.ID)
	m.Name = types.StringValue(j.Name)
	m.ProjectID = stringPtrOrNull(j.ProjectID)
	m.Image = types.StringValue(j.Image)
	if len(j.Command) == 0 {
		m.Command = types.ListNull(types.StringType)
	} else {
		m.Command, _ = types.ListValueFrom(ctx, types.StringType, j.Command)
	}
	m.Schedule = types.StringValue(j.Schedule)
	m.Timezone = types.StringValue(j.Timezone)
	m.CPULimit = types.Float64Value(j.CPULimit)
	m.MemoryLimitMB = types.Int64Value(j.MemoryLimitMB)
	m.TimeoutSeconds = types.Int64Value(j.TimeoutSeconds)
	m.Region = stringPtrOrNull(j.Region)
	m.Enabled = types.BoolValue(j.Enabled)
	m.NextRunAt = stringPtrOrNull(j.NextRunAt)

	// Values never come back. Keep the known ones while the names match;
	// otherwise record the API's names with empty values so the plan shows
	// the difference.
	known := map[string]string{}
	if !m.Environment.IsNull() && !m.Environment.IsUnknown() {
		_ = m.Environment.ElementsAs(ctx, &known, false)
	}
	if !sameKeys(known, j.EnvironmentKeys) {
		if len(j.EnvironmentKeys) == 0 {
			m.Environment = types.MapNull(types.StringType)
		} else {
			fresh := map[string]string{}
			for _, k := range j.EnvironmentKeys {
				fresh[k] = known[k]
			}
			m.Environment, _ = types.MapValueFrom(ctx, types.StringType, fresh)
		}
	}
}

func sameKeys(m map[string]string, keys []string) bool {
	if len(m) != len(keys) {
		return false
	}
	ks := append([]string(nil), keys...)
	sort.Strings(ks)
	for _, k := range ks {
		if _, ok := m[k]; !ok {
			return false
		}
	}
	return true
}

func (m *cronJobModel) commandAndEnv(ctx context.Context) ([]string, map[string]string) {
	var cmd []string
	if !m.Command.IsNull() && !m.Command.IsUnknown() {
		_ = m.Command.ElementsAs(ctx, &cmd, false)
	}
	env := map[string]string{}
	if !m.Environment.IsNull() && !m.Environment.IsUnknown() {
		_ = m.Environment.ElementsAs(ctx, &env, false)
	}
	return cmd, env
}

func (r *cronJobResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan cronJobModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	cmd, env := plan.commandAndEnv(ctx)
	j, err := r.client.CreateCronJob(ctx, client.CronJobCreate{
		Name:           plan.Name.ValueString(),
		Image:          plan.Image.ValueString(),
		Command:        cmd,
		Schedule:       plan.Schedule.ValueString(),
		Timezone:       plan.Timezone.ValueString(),
		ProjectID:      optString(plan.ProjectID),
		CPULimit:       plan.CPULimit.ValueFloat64(),
		MemoryLimitMB:  plan.MemoryLimitMB.ValueInt64(),
		TimeoutSeconds: plan.TimeoutSeconds.ValueInt64(),
		Environment:    env,
		Region:         optString(plan.Region),
	})
	if err != nil {
		resp.Diagnostics.AddError("Creating cron job failed", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), j.ID)...)
	if j.Enabled != plan.Enabled.ValueBool() {
		j, err = r.client.UpdateCronJob(ctx, j.ID, client.CronJobUpdate{
			Enabled: plan.Enabled.ValueBoolPointer(), Command: cmd, Environment: env,
		})
		if err != nil {
			resp.Diagnostics.AddError("Setting cron job's enabled flag failed", err.Error())
			return
		}
	}
	plan.fill(ctx, j)
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

func (r *cronJobResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state cronJobModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	j, err := r.client.GetCronJob(ctx, state.ID.ValueString())
	if client.IsNotFound(err) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Reading cron job failed", err.Error())
		return
	}
	if j.Source == "compose" {
		resp.Diagnostics.AddError("Cron job is defined in a compose file",
			"This job comes from its project's compose file. Manage it there, not with cargoforge_cron_job.")
		return
	}
	state.fill(ctx, j)
	resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
}

func (r *cronJobResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state cronJobModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	cmd, env := plan.commandAndEnv(ctx)
	j, err := r.client.UpdateCronJob(ctx, state.ID.ValueString(), client.CronJobUpdate{
		Enabled:        plan.Enabled.ValueBoolPointer(),
		Image:          plan.Image.ValueStringPointer(),
		Command:        cmd,
		Schedule:       plan.Schedule.ValueStringPointer(),
		Timezone:       plan.Timezone.ValueStringPointer(),
		CPULimit:       plan.CPULimit.ValueFloat64Pointer(),
		MemoryLimitMB:  plan.MemoryLimitMB.ValueInt64Pointer(),
		TimeoutSeconds: plan.TimeoutSeconds.ValueInt64Pointer(),
		Environment:    env,
	})
	if err != nil {
		resp.Diagnostics.AddError("Updating cron job failed", err.Error())
		return
	}
	plan.fill(ctx, j)
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

func (r *cronJobResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state cronJobModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	err := r.client.DeleteCronJob(ctx, state.ID.ValueString())
	if err != nil && !client.IsNotFound(err) {
		resp.Diagnostics.AddError("Deleting cron job failed", err.Error())
	}
}

func (r *cronJobResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}
