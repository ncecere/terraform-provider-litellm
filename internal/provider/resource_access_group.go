package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
)

var _ resource.Resource = &AccessGroupResource{}
var _ resource.ResourceWithImportState = &AccessGroupResource{}
var _ resource.ResourceWithUpgradeState = &AccessGroupResource{}

func NewAccessGroupResource() resource.Resource {
	return &AccessGroupResource{}
}

type AccessGroupResource struct {
	client *Client
}

type AccessGroupResourceModel struct {
	ID          types.String `tfsdk:"id"`
	AccessGroup types.String `tfsdk:"access_group"`
	ModelNames  types.Set    `tfsdk:"model_names"`
}

func (r *AccessGroupResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_access_group"
}

func (r *AccessGroupResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages a LiteLLM access group. Access groups allow you to group models together for access control on keys and teams.",
		Version:     1,
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Description: "The unique identifier for this access group (same as access_group name).",
				Computed:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"access_group": schema.StringAttribute{
				Description: "The name of the access group.",
				Required:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"model_names": schema.SetAttribute{
				Description: "Non-empty set of model names (model_name from litellm_model) to include in this access group. Order and duplicate values are ignored.",
				Required:    true,
				ElementType: types.StringType,
				Validators: []validator.Set{
					setvalidator.SizeAtLeast(1),
					setvalidator.ValueStringsAre(stringvalidator.LengthAtLeast(1)),
				},
			},
		},
	}
}

func (r *AccessGroupResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}

	client, ok := req.ProviderData.(*Client)
	if !ok {
		resp.Diagnostics.AddError(
			"Unexpected Resource Configure Type",
			fmt.Sprintf("Expected *Client, got: %T.", req.ProviderData),
		)
		return
	}

	r.client = client
}

func (r *AccessGroupResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var data AccessGroupResourceModel

	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	modelNames, err := accessGroupModelNames(ctx, data.ModelNames)
	if err != nil {
		resp.Diagnostics.AddError("Invalid Model Names", err.Error())
		return
	}

	createReq := map[string]interface{}{
		"access_group": data.AccessGroup.ValueString(),
		"model_names":  modelNames,
	}

	var result map[string]interface{}
	if err := r.client.DoRequestWithResponse(ctx, "POST", "/access_group/new", createReq, &result); err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to create access group: %s", err))
		return
	}

	data.ID = data.AccessGroup

	// Read back for full state
	if err := r.readAccessGroup(ctx, &data); err != nil {
		resp.Diagnostics.AddWarning("Read Error", fmt.Sprintf("Access group created but failed to read back: %s", err))
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *AccessGroupResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var data AccessGroupResourceModel

	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if err := r.readAccessGroup(ctx, &data); err != nil {
		if IsNotFoundError(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to read access group: %s", err))
		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *AccessGroupResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var data AccessGroupResourceModel

	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	var state AccessGroupResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Preserve IDs
	data.ID = state.ID
	data.AccessGroup = state.AccessGroup

	modelNames, err := accessGroupModelNames(ctx, data.ModelNames)
	if err != nil {
		resp.Diagnostics.AddError("Invalid Model Names", err.Error())
		return
	}

	updateReq := map[string]interface{}{
		"model_names": modelNames,
	}

	endpoint := fmt.Sprintf("/access_group/%s/update", data.AccessGroup.ValueString())
	var result map[string]interface{}
	if err := r.client.DoRequestWithResponse(ctx, "PUT", endpoint, updateReq, &result); err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to update access group: %s", err))
		return
	}

	// Read back for full state
	if err := r.readAccessGroup(ctx, &data); err != nil {
		resp.Diagnostics.AddWarning("Read Error", fmt.Sprintf("Access group updated but failed to read back: %s", err))
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *AccessGroupResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var data AccessGroupResourceModel

	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	endpoint := fmt.Sprintf("/access_group/%s/delete", data.AccessGroup.ValueString())
	if err := r.client.DoRequestWithResponse(ctx, "DELETE", endpoint, nil, nil); err != nil {
		if !IsNotFoundError(err) {
			resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to delete access group: %s", err))
			return
		}
	}
}

func (r *AccessGroupResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("access_group"), req.ID)...)
}

// UpgradeState migrates v0's ordered model_names list to v1's set. Terraform's
// JSON representation for both collections is an array, so the migration keeps
// every other attribute unchanged while sorting and removing duplicate names.
// Empty legacy state is preserved so an imported or stale object can still be
// refreshed; the v1 validator applies only to configuration.
func (r *AccessGroupResource) UpgradeState(ctx context.Context) map[int64]resource.StateUpgrader {
	return map[int64]resource.StateUpgrader{
		0: {
			PriorSchema: nil,
			StateUpgrader: func(ctx context.Context, req resource.UpgradeStateRequest, resp *resource.UpgradeStateResponse) {
				if req.RawState == nil {
					resp.Diagnostics.AddError("Unable to Upgrade Access Group State", "The prior raw state is unavailable.")
					return
				}

				var priorState map[string]json.RawMessage
				if err := json.Unmarshal(req.RawState.JSON, &priorState); err != nil {
					resp.Diagnostics.AddError("Unable to Upgrade Access Group State", fmt.Sprintf("Failed to decode prior state: %s", err))
					return
				}

				if rawModelNames, ok := priorState["model_names"]; ok && string(rawModelNames) != "null" {
					var modelNames []string
					if err := json.Unmarshal(rawModelNames, &modelNames); err != nil {
						resp.Diagnostics.AddError("Unable to Upgrade Access Group State", fmt.Sprintf("Failed to decode prior model_names: %s", err))
						return
					}
					modelNames = sortedUniqueStrings(modelNames)
					priorState["model_names"], _ = json.Marshal(modelNames)
				}

				upgradedJSON, err := json.Marshal(priorState)
				if err != nil {
					resp.Diagnostics.AddError("Unable to Upgrade Access Group State", fmt.Sprintf("Failed to encode upgraded state: %s", err))
					return
				}
				resp.DynamicValue = &tfprotov6.DynamicValue{JSON: upgradedJSON}
			},
		},
	}
}

func accessGroupModelNames(ctx context.Context, modelNames types.Set) ([]string, error) {
	var names []string
	if diagnostics := modelNames.ElementsAs(ctx, &names, false); diagnostics.HasError() {
		return nil, fmt.Errorf("failed to read model_names: %v", diagnostics.Errors())
	}
	return sortedUniqueStrings(names), nil
}

func sortedUniqueStrings(values []string) []string {
	if len(values) == 0 {
		return []string{}
	}

	result := append([]string(nil), values...)
	sort.Strings(result)
	writeIndex := 1
	for readIndex := 1; readIndex < len(result); readIndex++ {
		if result[readIndex] == result[writeIndex-1] {
			continue
		}
		result[writeIndex] = result[readIndex]
		writeIndex++
	}
	return result[:writeIndex]
}

func (r *AccessGroupResource) readAccessGroup(ctx context.Context, data *AccessGroupResourceModel) error {
	accessGroup := data.AccessGroup.ValueString()
	if accessGroup == "" {
		accessGroup = data.ID.ValueString()
	}

	endpoint := fmt.Sprintf("/access_group/%s/info", accessGroup)

	var result map[string]interface{}
	if err := r.client.DoRequestWithResponse(ctx, "GET", endpoint, nil, &result); err != nil {
		return err
	}

	// Update fields from response
	if ag, ok := result["access_group"].(string); ok {
		data.AccessGroup = types.StringValue(ag)
		data.ID = types.StringValue(ag)
	}

	if rawModelNames, ok := result["model_names"]; ok {
		modelNames, err := stringSetFromAPI(ctx, rawModelNames)
		if err != nil {
			return fmt.Errorf("invalid model_names response: %w", err)
		}
		data.ModelNames = modelNames
	}

	return nil
}
