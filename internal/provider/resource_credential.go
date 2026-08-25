package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
)

var _ resource.Resource = &CredentialResource{}
var _ resource.ResourceWithImportState = &CredentialResource{}
var _ resource.ResourceWithModifyPlan = &CredentialResource{}
var _ resource.ResourceWithUpgradeState = &CredentialResource{}

func NewCredentialResource() resource.Resource {
	return &CredentialResource{}
}

type CredentialResource struct {
	client *Client
}

type CredentialResourceModel struct {
	ID               types.String  `tfsdk:"id"`
	CredentialName   types.String  `tfsdk:"credential_name"`
	ModelID          types.String  `tfsdk:"model_id"`
	CredentialInfo   types.Dynamic `tfsdk:"credential_info"`
	CredentialValues types.Dynamic `tfsdk:"credential_values"`
}

type credentialAPIResponse struct {
	CredentialName   string          `json:"credential_name"`
	CredentialInfo   json.RawMessage `json:"credential_info"`
	CredentialValues json.RawMessage `json:"credential_values"`
}

type credentialRemote struct {
	name   string
	info   map[string]interface{}
	values map[string]interface{}
}

func (r *CredentialResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_credential"
}

func (r *CredentialResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Version:     1,
		Description: "Manages a LiteLLM credential with selective ownership of configured map keys.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Description: "The unique identifier for this credential (same as credential_name).",
				Computed:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"credential_name": schema.StringAttribute{
				Description: "Name of the credential.",
				Required:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"model_id": schema.StringAttribute{
				Description: "Create-only model deployment ID from which LiteLLM copies credential values. Use instead of a non-empty credential_values map. Changing or removing a configured model ID replaces the credential.",
				Optional:    true,
			},
			"credential_info": schema.DynamicAttribute{
				Description: "API-required credential metadata object. Omission is retained for HCL compatibility and is sent to LiteLLM as an empty object. Configured keys are selectively owned.",
				Optional:    true,
			},
			"credential_values": schema.DynamicAttribute{
				Description: "Sensitive credential values object. A non-empty object is one create alternative to model_id. Configured keys are selectively owned.",
				Optional:    true,
				Sensitive:   true,
			},
		},
	}
}

func (r *CredentialResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

// ModifyPlan enforces LiteLLM's create alternatives without invalidating
// metadata-only imports or unchanged legacy state that already contains both
// former attributes. It also replaces for create-only model_id changes and for
// top-level map key removals that LiteLLM PATCH cannot persist.
func (r *CredentialResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return
	}

	var plan CredentialResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if req.State.Raw.IsNull() {
		valuesKnown, valuesPresent := credentialValuesAlternative(plan.CredentialValues)
		modelKnown, modelPresent := credentialModelAlternative(plan.ModelID)
		if !valuesKnown || !modelKnown {
			return
		}
		if valuesPresent == modelPresent {
			resp.Diagnostics.AddError(
				"Invalid Credential Create Alternative",
				"Exactly one create source must be configured: a non-empty credential_values map or a non-empty model_id.",
			)
		}
		return
	}

	var state CredentialResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Use configuration, not an Optional plan value copied from state, to
	// distinguish explicit map omission/removal from unchanged ownership.
	var config CredentialResourceModel
	if !req.Config.Raw.IsNull() {
		resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
		if resp.Diagnostics.HasError() {
			return
		}
	} else {
		config = plan
	}

	if credentialModelIDChanged(state.ModelID, plan.ModelID) {
		resp.RequiresReplace = append(resp.RequiresReplace, path.Root("model_id"))
	}
	if credentialTopLevelKeysRemoved(state.CredentialInfo, config.CredentialInfo) {
		resp.RequiresReplace = append(resp.RequiresReplace, path.Root("credential_info"))
	}
	if credentialTopLevelKeysRemoved(state.CredentialValues, config.CredentialValues) {
		resp.RequiresReplace = append(resp.RequiresReplace, path.Root("credential_values"))
	}

	planValuesKnown, planValuesPresent := credentialValuesAlternative(plan.CredentialValues)
	planModelKnown, planModelPresent := credentialModelAlternative(plan.ModelID)
	stateValuesKnown, stateValuesPresent := credentialValuesAlternative(state.CredentialValues)
	stateModelKnown, stateModelPresent := credentialModelAlternative(state.ModelID)
	if !planValuesKnown || !planModelKnown || !stateValuesKnown || !stateModelKnown {
		return
	}
	legacyBoth := stateValuesPresent && stateModelPresent
	if planValuesPresent && planModelPresent && !legacyBoth {
		resp.Diagnostics.AddError(
			"Invalid Credential Create Alternative",
			"credential_values and model_id cannot both become create sources. Existing legacy state that already contains both is left unchanged for upgrade compatibility.",
		)
		return
	}
	if len(resp.RequiresReplace) != 0 && !legacyBoth && planValuesPresent == planModelPresent {
		resp.Diagnostics.AddError(
			"Missing Credential Replacement Source",
			"This change replaces the credential. The replacement must configure exactly one create source: a non-empty credential_values object or a non-empty model_id.",
		)
	}
}

func credentialValuesAlternative(value types.Dynamic) (known, present bool) {
	if value.IsUnknown() {
		return false, false
	}
	if value.IsNull() {
		return true, false
	}
	object, err := credentialDynamicToJSON(value)
	if err != nil {
		return true, false
	}
	return true, len(object) != 0
}

func credentialModelAlternative(value types.String) (known, present bool) {
	if value.IsUnknown() {
		return false, false
	}
	return true, !value.IsNull() && value.ValueString() != ""
}

func credentialModelIDChanged(state, plan types.String) bool {
	if state.IsUnknown() || plan.IsUnknown() {
		return false
	}
	stateValue := ""
	if !state.IsNull() {
		stateValue = state.ValueString()
	}
	planValue := ""
	if !plan.IsNull() {
		planValue = plan.ValueString()
	}
	return stateValue != planValue
}

func credentialTopLevelKeysRemoved(state, config types.Dynamic) bool {
	if state.IsNull() || state.IsUnknown() || config.IsUnknown() {
		return false
	}
	stateObject, err := credentialDynamicToJSON(state)
	if err != nil {
		return false
	}
	if config.IsNull() {
		return len(stateObject) != 0
	}
	configured, err := credentialDynamicToJSON(config)
	if err != nil {
		return false
	}
	for key := range stateObject {
		if _, ok := configured[key]; !ok {
			return true
		}
	}
	return false
}

func (r *CredentialResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var data CredentialResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	credentialRequest, err := buildCredentialCreateRequest(data)
	if err != nil {
		resp.Diagnostics.AddError("Credential Request Error", "The credential create values could not be encoded safely.")
		return
	}
	if err := r.client.DoRequestWithResponse(ctx, http.MethodPost, "/credentials", credentialRequest, nil); err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to create credential: %s", err))
		return
	}

	data.ID = data.CredentialName
	if err := r.readCredentialWithRetry(ctx, &data, 8); err != nil {
		// The mutation was accepted. Retain the planned, secret-bearing state so
		// Terraform can safely refresh or destroy the remote object later.
		resp.Diagnostics.AddWarning("Read Error", fmt.Sprintf("Credential was created but its safe read-back failed: %s", err))
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

// buildCredentialRequest is retained for source compatibility with existing
// provider tests and callers. Lifecycle code uses the error-returning helper.
func (r *CredentialResource) buildCredentialRequest(ctx context.Context, data *CredentialResourceModel) map[string]interface{} {
	request, _ := buildCredentialCreateRequest(*data)
	return request
}

func buildCredentialCreateRequest(data CredentialResourceModel) (map[string]interface{}, error) {
	info, err := credentialDynamicToJSON(data.CredentialInfo)
	if err != nil {
		return nil, err
	}
	if info == nil {
		info = map[string]interface{}{}
	}
	request := map[string]interface{}{
		"credential_name": data.CredentialName.ValueString(),
		"credential_info": info,
	}
	if !data.ModelID.IsNull() && !data.ModelID.IsUnknown() && data.ModelID.ValueString() != "" {
		request["model_id"] = data.ModelID.ValueString()
	}
	if !data.CredentialValues.IsNull() && !data.CredentialValues.IsUnknown() {
		values, err := credentialDynamicToJSON(data.CredentialValues)
		if err != nil {
			return nil, err
		}
		request["credential_values"] = values
	}
	return request, nil
}

func (r *CredentialResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var data CredentialResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if err := r.readCredential(ctx, &data); err != nil {
		if IsAPIErrorStatus(err, http.StatusNotFound) {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to read credential: %s", err))
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *CredentialResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan CredentialResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var state CredentialResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	plan.ID = state.ID

	remote, err := r.fetchCredentialByName(ctx, state.CredentialName.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to prepare credential update: %s", err))
		return
	}
	if remote.name != state.CredentialName.ValueString() {
		resp.Diagnostics.AddError("Client Error", "LiteLLM returned a credential identity that did not match the update target.")
		return
	}
	credentialRequest, err := buildCredentialPatchRequest(state, plan, remote)
	if err != nil {
		resp.Diagnostics.AddError("Credential Update Safety Error", "The update was not sent because API-added or masked credential data could not be preserved safely.")
		return
	}

	endpoint := credentialMutationPath(plan.CredentialName.ValueString())
	if err := r.client.DoRequestWithResponse(ctx, http.MethodPatch, endpoint, credentialRequest, nil); err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to update credential: %s", err))
		return
	}
	if err := r.readCredentialWithRetry(ctx, &plan, 8); err != nil {
		// PATCH was accepted, so keep the planned state instead of losing the
		// management identity after a transient or malformed read response.
		resp.Diagnostics.AddWarning("Read Error", fmt.Sprintf("Credential was updated but its safe read-back failed: %s", err))
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func buildCredentialPatchRequest(state, plan CredentialResourceModel, remote credentialRemote) (map[string]interface{}, error) {
	priorInfo, err := credentialDynamicToJSON(state.CredentialInfo)
	if err != nil {
		return nil, err
	}
	if priorInfo == nil {
		priorInfo = map[string]interface{}{}
	}
	desiredInfo, err := credentialDynamicToJSON(plan.CredentialInfo)
	if err != nil {
		return nil, err
	}
	if desiredInfo == nil {
		desiredInfo = map[string]interface{}{}
	}
	infoPatch, err := hydrateCredentialPatch(remote.info, priorInfo, desiredInfo, false)
	if err != nil {
		return nil, err
	}

	priorValues, err := credentialDynamicToJSON(state.CredentialValues)
	if err != nil {
		return nil, err
	}
	if priorValues == nil {
		priorValues = map[string]interface{}{}
	}
	desiredValues, err := credentialDynamicToJSON(plan.CredentialValues)
	if err != nil {
		return nil, err
	}
	if desiredValues == nil {
		desiredValues = map[string]interface{}{}
	}
	valuesPatch, err := hydrateCredentialPatch(remote.values, priorValues, desiredValues, true)
	if err != nil {
		return nil, err
	}

	// CredentialItem requires both dictionaries on PATCH. Empty objects are
	// intentional and must never be omitted.
	return map[string]interface{}{
		"credential_name":   plan.CredentialName.ValueString(),
		"credential_info":   infoPatch,
		"credential_values": valuesPatch,
	}, nil
}

func (r *CredentialResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var data CredentialResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	endpoint := credentialMutationPath(data.CredentialName.ValueString())
	if err := r.client.DoRequestWithResponse(ctx, http.MethodDelete, endpoint, nil, nil); err != nil {
		if !IsAPIErrorStatus(err, http.StatusNotFound) {
			resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to delete credential: %s", err))
		}
	}
}

func (r *CredentialResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if req.ID == "" {
		resp.Diagnostics.AddError("Invalid Credential Import", "The credential import ID must be a non-empty credential name.")
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("credential_name"), req.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("model_id"), types.StringNull())...)
	// Metadata is readable and safe to reconstruct. Secret values and the
	// transient model source are not; null explicitly means metadata-only
	// ownership and prevents a masked API value entering state.
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("credential_info"), types.DynamicUnknown())...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("credential_values"), types.DynamicNull())...)
}

func (r *CredentialResource) readCredential(ctx context.Context, data *CredentialResourceModel) error {
	credentialName := data.CredentialName.ValueString()
	if credentialName == "" {
		credentialName = data.ID.ValueString()
	}
	remote, err := r.fetchCredentialByName(ctx, credentialName)
	if err != nil {
		return err
	}
	if remote.name != credentialName {
		return errors.New("LiteLLM returned a credential identity that did not match the requested resource")
	}

	info, err := reconcileCredentialMap(remote.info, data.CredentialInfo, false)
	if err != nil {
		return err
	}
	values, err := reconcileCredentialMap(remote.values, data.CredentialValues, true)
	if err != nil {
		return err
	}

	// Commit only after every field validates, so malformed or unsafe responses
	// cannot partially corrupt state.
	data.CredentialName = types.StringValue(remote.name)
	data.ID = types.StringValue(remote.name)
	data.CredentialInfo = info
	data.CredentialValues = values
	return nil
}

func (r *CredentialResource) fetchCredentialByName(ctx context.Context, credentialName string) (credentialRemote, error) {
	var result credentialAPIResponse
	if err := r.client.DoRequestWithResponse(ctx, http.MethodGet, credentialByNamePath(credentialName), nil, &result); err != nil {
		return credentialRemote{}, err
	}
	return decodeCredentialResponse(result)
}

func decodeCredentialResponse(result credentialAPIResponse) (credentialRemote, error) {
	if result.CredentialName == "" || len(result.CredentialInfo) == 0 || len(result.CredentialValues) == 0 {
		return credentialRemote{}, errors.New("LiteLLM returned a malformed credential response")
	}
	info, err := decodeCredentialJSONObject(result.CredentialInfo)
	if err != nil {
		return credentialRemote{}, err
	}
	values, err := decodeCredentialJSONObject(result.CredentialValues)
	if err != nil {
		return credentialRemote{}, err
	}
	return credentialRemote{name: result.CredentialName, info: info, values: values}, nil
}

func decodeCredentialJSONObject(raw json.RawMessage) (map[string]interface{}, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var result map[string]interface{}
	if err := decoder.Decode(&result); err != nil || result == nil {
		return nil, errors.New("LiteLLM returned a malformed credential map")
	}
	return result, nil
}

func (r *CredentialResource) readCredentialWithRetry(ctx context.Context, data *CredentialResourceModel, maxRetries int) error {
	var err error
	delay := time.Second
	maxDelay := 10 * time.Second
	for attempt := 0; attempt < maxRetries; attempt++ {
		err = r.readCredential(ctx, data)
		if err == nil {
			return nil
		}
		if !IsAPIErrorStatus(err, http.StatusNotFound) {
			return err
		}
		if attempt < maxRetries-1 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(delay):
			}
			delay *= 2
			if delay > maxDelay {
				delay = maxDelay
			}
		}
	}
	return err
}

func credentialByNamePath(name string) string {
	return "/credentials/by_name/" + escapeCredentialPathValue(name)
}

func credentialByModelPath(modelID string) string {
	return "/credentials/by_model/" + escapeCredentialPathValue(modelID)
}

func credentialMutationPath(name string) string {
	return "/credentials/" + escapeCredentialPathValue(name)
}

func escapeCredentialPathValue(value string) string {
	escaped := url.PathEscape(value)
	// Dot segments are valid RFC path characters but unsafe as complete path
	// segments in intermediaries that normalize traversal before routing.
	return strings.ReplaceAll(escaped, ".", "%2E")
}

// UpgradeState preserves v0 JSON while allowing former map(string) elements to
// decode as map(dynamic). No identity, configured value, model_id, or null/empty
// distinction is rewritten, preventing no-op upgrades from planning replacement.
func (r *CredentialResource) UpgradeState(ctx context.Context) map[int64]resource.StateUpgrader {
	return map[int64]resource.StateUpgrader{
		0: {
			PriorSchema: nil,
			StateUpgrader: func(ctx context.Context, req resource.UpgradeStateRequest, resp *resource.UpgradeStateResponse) {
				if req.RawState == nil || len(req.RawState.JSON) == 0 {
					resp.Diagnostics.AddError("Unable to Upgrade Credential State", "The prior credential state is unavailable.")
					return
				}
				var state map[string]json.RawMessage
				if err := json.Unmarshal(req.RawState.JSON, &state); err != nil {
					resp.Diagnostics.AddError("Unable to Upgrade Credential State", "The prior credential state could not be decoded.")
					return
				}
				upgraded, err := json.Marshal(state)
				if err != nil {
					resp.Diagnostics.AddError("Unable to Upgrade Credential State", "The credential state could not be encoded for the current schema.")
					return
				}
				resp.DynamicValue = &tfprotov6.DynamicValue{JSON: upgraded}
			},
		},
	}
}
