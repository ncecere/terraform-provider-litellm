package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var _ resource.Resource = &OrganizationMemberResource{}
var _ resource.ResourceWithImportState = &OrganizationMemberResource{}

var organizationMemberRoles = []string{
	"org_admin",
	"internal_user",
	"internal_user_viewer",
}

func NewOrganizationMemberResource() resource.Resource {
	return &OrganizationMemberResource{}
}

type OrganizationMemberResource struct {
	client *Client
}

type OrganizationMemberResourceModel struct {
	ID                      types.String  `tfsdk:"id"`
	OrganizationID          types.String  `tfsdk:"organization_id"`
	UserID                  types.String  `tfsdk:"user_id"`
	UserEmail               types.String  `tfsdk:"user_email"`
	Role                    types.String  `tfsdk:"role"`
	MaxBudgetInOrganization types.Float64 `tfsdk:"max_budget_in_organization"`
}

type organizationMemberAPIModel struct {
	UserID             string          `json:"user_id"`
	OrganizationID     string          `json:"organization_id"`
	UserRole           *string         `json:"user_role"`
	UserEmail          *string         `json:"user_email"`
	BudgetID           *string         `json:"budget_id"`
	LiteLLMBudgetTable json.RawMessage `json:"litellm_budget_table"`
}

type organizationMemberBudgetAPIModel struct {
	BudgetID  *string  `json:"budget_id"`
	MaxBudget *float64 `json:"max_budget"`
}

type organizationMemberUserAPIModel struct {
	UserID    string  `json:"user_id"`
	UserEmail *string `json:"user_email"`
}

type organizationMemberAddAPIResponse struct {
	OrganizationID                 string                           `json:"organization_id"`
	UpdatedUsers                   []organizationMemberUserAPIModel `json:"updated_users"`
	UpdatedOrganizationMemberships []json.RawMessage                `json:"updated_organization_memberships"`
}

type organizationInfoAPIResponse struct {
	OrganizationID string          `json:"organization_id"`
	Members        json.RawMessage `json:"members"`
}

func (r *OrganizationMemberResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_organization_member"
}

func (r *OrganizationMemberResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages a member of a LiteLLM organization. If the user does not exist, LiteLLM creates it as part of adding the membership.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Description: "Canonical membership identifier in organization_id:user_id form.",
				Computed:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"organization_id": schema.StringAttribute{
				Description: "The organization ID.",
				Required:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"user_id": schema.StringAttribute{
				Description: "The user ID to add. Either user_id or user_email must be provided. When both are set, LiteLLM first looks up user_id and falls back to an existing user_email if that ID does not exist. Email-resolved creates are stored with the canonical user_id returned by LiteLLM.",
				Optional:    true,
				Computed:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
					stringplanmodifier.RequiresReplace(),
				},
			},
			"user_email": schema.StringAttribute{
				Description: "The user email used to resolve or create a user. Either user_id or user_email must be provided. This resource does not manage the user's email after LiteLLM resolves a user_id.",
				Optional:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"role": schema.StringAttribute{
				Description: "The member's organization role. LiteLLM v1.98.0 accepts org_admin, internal_user, or internal_user_viewer.",
				Required:    true,
				Validators: []validator.String{
					stringvalidator.OneOf(organizationMemberRoles...),
				},
			},
			"max_budget_in_organization": schema.Float64Attribute{
				Description: "Maximum spend for this user within the organization. LiteLLM v1.98.0 can set or change this value but cannot clear it in place; removing a previously configured value fails safely and requires replacement of the membership.",
				Optional:    true,
			},
		},
	}
}

func (r *OrganizationMemberResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

func organizationMemberIdentity(data *OrganizationMemberResourceModel) (string, string, error) {
	userID := ""
	if !data.UserID.IsNull() && !data.UserID.IsUnknown() {
		userID = data.UserID.ValueString()
	}
	userEmail := ""
	if !data.UserEmail.IsNull() && !data.UserEmail.IsUnknown() {
		userEmail = data.UserEmail.ValueString()
	}
	if userID == "" && userEmail == "" {
		return "", "", fmt.Errorf("either user_id or user_email must be a known, non-empty value")
	}
	return userID, userEmail, nil
}

func buildOrganizationMemberAddRequest(data *OrganizationMemberResourceModel) (map[string]interface{}, error) {
	userID, userEmail, err := organizationMemberIdentity(data)
	if err != nil {
		return nil, err
	}
	member := map[string]interface{}{"role": data.Role.ValueString()}
	if userID != "" {
		member["user_id"] = userID
	}
	if userEmail != "" {
		member["user_email"] = userEmail
	}

	// v1.98.0 declares max_budget_in_organization on the add model but the
	// endpoint implementation ignores it. Budget persistence is deliberately
	// sequenced through /organization/member_update after the add succeeds.
	return map[string]interface{}{
		"organization_id": data.OrganizationID.ValueString(),
		"member":          member,
	}, nil
}

func buildOrganizationMemberUpdateRequest(data *OrganizationMemberResourceModel) (map[string]interface{}, error) {
	userID, userEmail, err := organizationMemberIdentity(data)
	if err != nil {
		return nil, err
	}
	request := map[string]interface{}{
		"organization_id": data.OrganizationID.ValueString(),
		"role":            data.Role.ValueString(),
	}
	// LiteLLM gives user_id precedence when both identifiers are present. Once
	// resolved, use only that canonical identity for update and delete.
	if userID != "" {
		request["user_id"] = userID
	} else {
		request["user_email"] = userEmail
	}
	if !data.MaxBudgetInOrganization.IsNull() && !data.MaxBudgetInOrganization.IsUnknown() {
		request["max_budget_in_organization"] = data.MaxBudgetInOrganization.ValueFloat64()
	}
	return request, nil
}

func buildOrganizationMemberDeleteRequest(data *OrganizationMemberResourceModel) (map[string]interface{}, error) {
	userID, userEmail, err := organizationMemberIdentity(data)
	if err != nil {
		return nil, err
	}
	request := map[string]interface{}{"organization_id": data.OrganizationID.ValueString()}
	if userID != "" {
		request["user_id"] = userID
	} else {
		request["user_email"] = userEmail
	}
	return request, nil
}

func isOrganizationMemberRole(role string) bool {
	for _, allowed := range organizationMemberRoles {
		if role == allowed {
			return true
		}
	}
	return false
}

func decodeOrganizationMember(raw json.RawMessage) (organizationMemberAPIModel, error) {
	var member organizationMemberAPIModel
	if len(raw) == 0 || string(raw) == "null" {
		return member, fmt.Errorf("membership is null or missing")
	}
	if err := json.Unmarshal(raw, &member); err != nil {
		return member, fmt.Errorf("invalid membership object: %w", err)
	}
	if member.UserID == "" {
		return member, fmt.Errorf("membership is missing user_id")
	}
	if member.OrganizationID == "" {
		return member, fmt.Errorf("membership is missing organization_id")
	}
	return member, nil
}

func applyOrganizationMemberResponse(data *OrganizationMemberResourceModel, member organizationMemberAPIModel) error {
	if member.UserRole == nil || !isOrganizationMemberRole(*member.UserRole) {
		return fmt.Errorf("membership has missing or unsupported user_role")
	}
	if len(member.LiteLLMBudgetTable) == 0 {
		return fmt.Errorf("membership is missing litellm_budget_table")
	}

	data.UserID = types.StringValue(member.UserID)
	data.Role = types.StringValue(*member.UserRole)
	data.ID = types.StringValue(fmt.Sprintf("%s:%s", data.OrganizationID.ValueString(), member.UserID))
	if data.UserEmail.IsUnknown() && member.UserEmail != nil && *member.UserEmail != "" {
		data.UserEmail = types.StringValue(*member.UserEmail)
	}

	if string(member.LiteLLMBudgetTable) == "null" {
		if member.BudgetID != nil && *member.BudgetID != "" {
			return fmt.Errorf("membership budget_id %q has a null litellm_budget_table", *member.BudgetID)
		}
		data.MaxBudgetInOrganization = types.Float64Null()
		return nil
	}
	var budget organizationMemberBudgetAPIModel
	if err := json.Unmarshal(member.LiteLLMBudgetTable, &budget); err != nil {
		return fmt.Errorf("invalid litellm_budget_table: %w", err)
	}
	if member.BudgetID != nil && *member.BudgetID != "" {
		if budget.BudgetID == nil || *budget.BudgetID != *member.BudgetID {
			return fmt.Errorf("litellm_budget_table budget_id does not match membership budget_id %q", *member.BudgetID)
		}
	} else if budget.BudgetID != nil && *budget.BudgetID != "" {
		return fmt.Errorf("litellm_budget_table has budget_id %q but the membership does not", *budget.BudgetID)
	}
	if budget.MaxBudget == nil {
		data.MaxBudgetInOrganization = types.Float64Null()
	} else {
		data.MaxBudgetInOrganization = types.Float64Value(*budget.MaxBudget)
	}
	return nil
}

func decodeOrganizationMemberAddResponse(raw json.RawMessage, data *OrganizationMemberResourceModel) (organizationMemberAPIModel, error) {
	var response organizationMemberAddAPIResponse
	if err := json.Unmarshal(raw, &response); err != nil {
		return organizationMemberAPIModel{}, fmt.Errorf("invalid add response: %w", err)
	}
	if response.OrganizationID != data.OrganizationID.ValueString() {
		return organizationMemberAPIModel{}, fmt.Errorf("add response organization_id %q does not match %q", response.OrganizationID, data.OrganizationID.ValueString())
	}
	if len(response.UpdatedUsers) != 1 || len(response.UpdatedOrganizationMemberships) != 1 {
		return organizationMemberAPIModel{}, fmt.Errorf("add response must contain exactly one updated user and one updated organization membership")
	}
	member, err := decodeOrganizationMember(response.UpdatedOrganizationMemberships[0])
	if err != nil {
		return member, err
	}
	if member.OrganizationID != response.OrganizationID {
		return member, fmt.Errorf("updated membership organization_id %q does not match response organization_id %q", member.OrganizationID, response.OrganizationID)
	}
	if response.UpdatedUsers[0].UserID == "" || response.UpdatedUsers[0].UserID != member.UserID {
		return member, fmt.Errorf("updated user and membership user_id values are missing or inconsistent")
	}
	userID, userEmail, _ := organizationMemberIdentity(data)
	if userID != "" && member.UserID != userID {
		return member, fmt.Errorf("add response user_id %q does not match requested user_id %q", member.UserID, userID)
	}
	if userID == "" && (response.UpdatedUsers[0].UserEmail == nil || *response.UpdatedUsers[0].UserEmail != userEmail) {
		return member, fmt.Errorf("add response user_email does not match the requested email identity")
	}
	validated := *data
	if err := applyOrganizationMemberResponse(&validated, member); err != nil {
		return member, fmt.Errorf("invalid updated membership: %w", err)
	}
	if validated.Role.ValueString() != data.Role.ValueString() {
		return member, fmt.Errorf("updated membership user_role %q does not match requested role %q", validated.Role.ValueString(), data.Role.ValueString())
	}
	return member, nil
}

// doOrganizationMemberMutation returns accepted=true once LiteLLM has returned
// a 2xx status, even if its response body is malformed. Create uses that bit to
// retain state after a mutation the provider owns but cannot fully decode.
func (r *OrganizationMemberResource) doOrganizationMemberMutation(ctx context.Context, method, endpoint string, requestBody interface{}) (accepted bool, raw json.RawMessage, err error) {
	response, err := r.client.DoRequest(ctx, method, endpoint, requestBody)
	if err != nil {
		return false, nil, err
	}
	defer response.Body.Close()

	body, readErr := io.ReadAll(response.Body)
	if readErr != nil {
		if response.StatusCode >= 200 && response.StatusCode < 300 {
			return true, nil, fmt.Errorf("failed to read successful response body: %w", readErr)
		}
		return false, nil, fmt.Errorf("failed to read error response body: %w", readErr)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return false, nil, &APIError{StatusCode: response.StatusCode, Body: string(body)}
	}
	if len(body) == 0 || !json.Valid(body) {
		return true, nil, fmt.Errorf("successful response body is empty or malformed JSON")
	}
	return true, json.RawMessage(body), nil
}

// hydrateOrganizationMemberBudget handles a v1.98.0 compatibility gap:
// /organization/info declares the nested budget in its response model, but its
// Prisma include only loads each member's user relation. When a membership has
// a budget_id and the relation is consequently null or omitted, /budget/info
// is the authoritative read-only fallback for the same budget row.
func (r *OrganizationMemberResource) hydrateOrganizationMemberBudget(ctx context.Context, member *organizationMemberAPIModel) error {
	if len(member.LiteLLMBudgetTable) > 0 && string(member.LiteLLMBudgetTable) != "null" {
		return nil
	}
	if member.BudgetID == nil || *member.BudgetID == "" {
		if len(member.LiteLLMBudgetTable) == 0 {
			return fmt.Errorf("membership is missing litellm_budget_table")
		}
		return nil
	}

	var budgets []json.RawMessage
	request := map[string]interface{}{"budgets": []string{*member.BudgetID}}
	if err := r.client.DoRequestWithResponse(ctx, http.MethodPost, "/budget/info", request, &budgets); err != nil {
		return fmt.Errorf("unable to read membership budget_id %q: %w", *member.BudgetID, err)
	}
	if len(budgets) != 1 {
		return fmt.Errorf("budget info response for budget_id %q must contain exactly one budget", *member.BudgetID)
	}
	var budget organizationMemberBudgetAPIModel
	if err := json.Unmarshal(budgets[0], &budget); err != nil {
		return fmt.Errorf("invalid budget info response for budget_id %q: %w", *member.BudgetID, err)
	}
	if budget.BudgetID == nil || *budget.BudgetID != *member.BudgetID {
		return fmt.Errorf("budget info response does not match membership budget_id %q", *member.BudgetID)
	}
	member.LiteLLMBudgetTable = budgets[0]
	return nil
}

func (r *OrganizationMemberResource) readOrganizationMember(ctx context.Context, data *OrganizationMemberResourceModel) (bool, error) {
	userID, userEmail, err := organizationMemberIdentity(data)
	if err != nil {
		return false, err
	}
	organizationID := data.OrganizationID.ValueString()
	endpoint := fmt.Sprintf("/organization/info?organization_id=%s", url.QueryEscape(organizationID))

	var response organizationInfoAPIResponse
	if err := r.client.DoRequestWithResponse(ctx, http.MethodGet, endpoint, nil, &response); err != nil {
		return false, err
	}
	if response.OrganizationID != organizationID {
		return false, fmt.Errorf("organization info response organization_id %q does not match %q", response.OrganizationID, organizationID)
	}
	if len(response.Members) == 0 || string(response.Members) == "null" {
		return false, fmt.Errorf("organization info response is missing the members array")
	}
	var rawMembers []json.RawMessage
	if err := json.Unmarshal(response.Members, &rawMembers); err != nil {
		return false, fmt.Errorf("organization info response has an invalid members array: %w", err)
	}

	for _, rawMember := range rawMembers {
		member, err := decodeOrganizationMember(rawMember)
		if err != nil {
			return false, fmt.Errorf("organization info response contains an invalid member: %w", err)
		}
		if member.OrganizationID != organizationID {
			return false, fmt.Errorf("organization info response contains a member for organization_id %q", member.OrganizationID)
		}
		memberEmail := ""
		if member.UserEmail != nil {
			memberEmail = *member.UserEmail
		}
		if !matchOrganizationMember(member.UserID, memberEmail, userID, userEmail) {
			continue
		}
		if err := r.hydrateOrganizationMemberBudget(ctx, &member); err != nil {
			return false, err
		}
		if err := applyOrganizationMemberResponse(data, member); err != nil {
			return false, err
		}
		return true, nil
	}
	return false, nil
}

func matchOrganizationMember(memberUserID, memberUserEmail, targetUserID, targetUserEmail string) bool {
	if targetUserID != "" {
		return memberUserID == targetUserID
	}
	if targetUserEmail != "" {
		return memberUserEmail == targetUserEmail
	}
	return false
}

// readOrganizationMemberWithEmailFallback mirrors member_add identity
// resolution when both inputs are configured. LiteLLM first looks up user_id,
// but if that user does not exist it can resolve an existing user_email to a
// different canonical ID. Normal lifecycle reads deliberately remain pinned to
// the canonical user_id; this fallback is only for create preflight/recovery.
func (r *OrganizationMemberResource) readOrganizationMemberWithEmailFallback(ctx context.Context, data *OrganizationMemberResourceModel) (bool, error) {
	exists, err := r.readOrganizationMember(ctx, data)
	if err != nil || exists {
		return exists, err
	}
	userID, userEmail, identityErr := organizationMemberIdentity(data)
	if identityErr != nil || userID == "" || userEmail == "" {
		return false, identityErr
	}
	byEmail := *data
	byEmail.UserID = types.StringNull()
	exists, err = r.readOrganizationMember(ctx, &byEmail)
	if err != nil || !exists {
		return exists, err
	}
	*data = byEmail
	return true, nil
}

func (r *OrganizationMemberResource) recoverOwnedOrganizationMember(ctx context.Context, owned OrganizationMemberResourceModel) (OrganizationMemberResourceModel, bool, error) {
	observed := owned
	exists, err := r.readOrganizationMemberWithEmailFallback(ctx, &observed)
	if err != nil || !exists {
		return owned, exists, err
	}
	return observed, true, nil
}

func (r *OrganizationMemberResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var data OrganizationMemberResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if _, _, err := organizationMemberIdentity(&data); err != nil {
		resp.Diagnostics.AddError("Missing Member Identity", err.Error())
		return
	}

	// Refuse implicit adoption. A post-failure membership is deliberately not
	// adopted because LiteLLM provides no operation identity that proves whether
	// this request or a concurrent actor created it.
	preflight := data
	preexisting, err := r.readOrganizationMemberWithEmailFallback(ctx, &preflight)
	if err != nil {
		resp.Diagnostics.AddError("Organization Member Preflight Error", fmt.Sprintf("Unable to verify that the organization member does not already exist: %s", err))
		return
	}
	if preexisting {
		resp.Diagnostics.AddError("Organization Member Already Exists", "The user is already a member of this organization. Import the membership before managing it with Terraform.")
		return
	}

	addRequest, err := buildOrganizationMemberAddRequest(&data)
	if err != nil {
		resp.Diagnostics.AddError("Invalid Member Identity", err.Error())
		return
	}
	accepted, rawAddResponse, addErr := r.doOrganizationMemberMutation(ctx, http.MethodPost, "/organization/member_add", addRequest)
	if addErr != nil && !accepted {
		postflight := data
		exists, verifyErr := r.readOrganizationMemberWithEmailFallback(ctx, &postflight)
		if verifyErr == nil && exists {
			resp.Diagnostics.AddError(
				"Ambiguous Organization Member Creation",
				"The add request failed, but the user is now present in the organization. The provider cannot prove who created the membership and did not adopt it. Verify ownership, then import it by organization_id:user_id.",
			)
			return
		}
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to add organization member: %s", addErr))
		return
	}

	// A successful add is provider-owned even if LiteLLM's response is malformed.
	// Start from the known post-add contract: the membership exists with no
	// persisted member budget because v1.98.0 ignores that field on member_add.
	owned := data
	owned.MaxBudgetInOrganization = types.Float64Null()
	member, decodeErr := decodeOrganizationMemberAddResponse(rawAddResponse, &data)
	if addErr == nil && decodeErr == nil {
		owned.UserID = types.StringValue(member.UserID)
		owned.ID = types.StringValue(fmt.Sprintf("%s:%s", owned.OrganizationID.ValueString(), member.UserID))
		owned.Role = types.StringValue(*member.UserRole)
	} else {
		if !owned.UserID.IsNull() && !owned.UserID.IsUnknown() && owned.UserID.ValueString() != "" {
			owned.ID = types.StringValue(fmt.Sprintf("%s:%s", owned.OrganizationID.ValueString(), owned.UserID.ValueString()))
		} else {
			// Temporary legacy-compatible recovery identity. A successful read
			// canonicalizes it to organization_id:user_id.
			owned.ID = types.StringValue(fmt.Sprintf("%s:%s", owned.OrganizationID.ValueString(), owned.UserEmail.ValueString()))
		}
		recovered, _, recoverErr := r.recoverOwnedOrganizationMember(ctx, owned)
		if recoverErr == nil {
			owned = recovered
		}
		resp.Diagnostics.Append(resp.State.Set(ctx, &owned)...)
		responseErr := addErr
		if responseErr == nil {
			responseErr = decodeErr
		}
		resp.Diagnostics.AddError(
			"Malformed Organization Member Add Response",
			fmt.Sprintf("LiteLLM accepted the add, so the membership was retained in state, but its response did not match the v1.98.0 contract: %s", responseErr),
		)
		return
	}

	if !data.MaxBudgetInOrganization.IsNull() && !data.MaxBudgetInOrganization.IsUnknown() {
		budgetUpdate := owned
		budgetUpdate.MaxBudgetInOrganization = data.MaxBudgetInOrganization
		updateRequest, requestErr := buildOrganizationMemberUpdateRequest(&budgetUpdate)
		if requestErr != nil {
			resp.Diagnostics.Append(resp.State.Set(ctx, &owned)...)
			resp.Diagnostics.AddError("Invalid Member Identity", requestErr.Error())
			return
		}
		updateAccepted, rawUpdateResponse, updateErr := r.doOrganizationMemberMutation(ctx, http.MethodPatch, "/organization/member_update", updateRequest)
		if updateErr == nil {
			var updatedMember organizationMemberAPIModel
			updatedMember, updateErr = decodeOrganizationMember(rawUpdateResponse)
			if updateErr == nil {
				if updatedMember.OrganizationID != owned.OrganizationID.ValueString() || updatedMember.UserID != owned.UserID.ValueString() {
					updateErr = fmt.Errorf("update response membership identity does not match the created membership")
				} else {
					confirmed := budgetUpdate
					updateErr = applyOrganizationMemberResponse(&confirmed, updatedMember)
					if updateErr == nil && (confirmed.Role.ValueString() != budgetUpdate.Role.ValueString() || confirmed.MaxBudgetInOrganization.IsNull() || confirmed.MaxBudgetInOrganization.ValueFloat64() != budgetUpdate.MaxBudgetInOrganization.ValueFloat64()) {
						updateErr = fmt.Errorf("update response did not confirm the requested role and max_budget_in_organization")
					}
					if updateErr == nil {
						owned = confirmed
					}
				}
			}
		}
		if updateErr != nil {
			recovered, _, recoverErr := r.recoverOwnedOrganizationMember(ctx, owned)
			if recoverErr == nil {
				owned = recovered
			}
			resp.Diagnostics.Append(resp.State.Set(ctx, &owned)...)
			title := "Organization Member Budget Follow-up Error"
			if updateAccepted {
				title = "Malformed Organization Member Budget Response"
			}
			resp.Diagnostics.AddError(title, fmt.Sprintf("The membership was created and retained in state, but its max budget could not be confirmed through /organization/member_update: %s", updateErr))
			return
		}
	}

	observed, exists, readErr := r.recoverOwnedOrganizationMember(ctx, owned)
	if readErr != nil {
		resp.Diagnostics.Append(resp.State.Set(ctx, &owned)...)
		resp.Diagnostics.AddError("Organization Member Read-Back Error", fmt.Sprintf("The membership was created and retained in state, but it could not be verified: %s", readErr))
		return
	}
	if !exists {
		resp.Diagnostics.Append(resp.State.Set(ctx, &owned)...)
		resp.Diagnostics.AddError("Organization Member Missing After Create", "LiteLLM accepted the create request, but the user is not present in the organization's members array. The provider retained the owned identity in state.")
		return
	}
	if observed.Role.ValueString() != data.Role.ValueString() || !sameOrganizationMemberBudget(observed.MaxBudgetInOrganization, data.MaxBudgetInOrganization) {
		resp.Diagnostics.Append(resp.State.Set(ctx, &observed)...)
		resp.Diagnostics.AddError("Organization Member Create Verification Failed", "The authoritative organization member role or nested budget does not match the requested value.")
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &observed)...)
}

func (r *OrganizationMemberResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var data OrganizationMemberResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	exists, err := r.readOrganizationMember(ctx, &data)
	if err != nil {
		if IsAPIErrorStatus(err, http.StatusNotFound) {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to read organization member: %s", err))
		return
	}
	if !exists {
		resp.State.RemoveResource(ctx)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *OrganizationMemberResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var data OrganizationMemberResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var state OrganizationMemberResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	data.ID = state.ID
	data.UserID = state.UserID
	desiredRole := data.Role.ValueString()
	desiredBudget := data.MaxBudgetInOrganization
	if !state.MaxBudgetInOrganization.IsNull() && data.MaxBudgetInOrganization.IsNull() {
		resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
		resp.Diagnostics.AddError(
			"Unsupported Organization Member Budget Clear",
			"LiteLLM v1.98.0 ignores max_budget_in_organization=null on /organization/member_update, so the provider did not send a mutation that would falsely report a clear. Replace the membership to remove its effective member budget.",
		)
		return
	}

	updateRequest, err := buildOrganizationMemberUpdateRequest(&data)
	if err != nil {
		resp.Diagnostics.AddError("Invalid Member Identity", err.Error())
		return
	}
	accepted, rawUpdateResponse, updateErr := r.doOrganizationMemberMutation(ctx, http.MethodPatch, "/organization/member_update", updateRequest)
	if updateErr == nil {
		var updatedMember organizationMemberAPIModel
		updatedMember, updateErr = decodeOrganizationMember(rawUpdateResponse)
		if updateErr == nil {
			if updatedMember.OrganizationID != data.OrganizationID.ValueString() || updatedMember.UserID != data.UserID.ValueString() {
				updateErr = fmt.Errorf("update response membership identity does not match the requested membership")
			} else {
				confirmed := data
				updateErr = applyOrganizationMemberResponse(&confirmed, updatedMember)
				if updateErr == nil && (confirmed.Role.ValueString() != desiredRole || !sameOrganizationMemberBudget(confirmed.MaxBudgetInOrganization, desiredBudget)) {
					updateErr = fmt.Errorf("update response did not confirm the requested role and max_budget_in_organization")
				}
				if updateErr == nil {
					data = confirmed
				}
			}
		}
	}
	if updateErr != nil {
		// A transport failure can be ambiguous even before an HTTP status is
		// available, and a 2xx response can be malformed after the mutation was
		// committed. Always reconcile after a sent update and write either the
		// observed state or the prior state before returning the diagnostic.
		observed := state
		exists, readErr := r.readOrganizationMember(ctx, &observed)
		switch {
		case readErr == nil && exists:
			resp.Diagnostics.Append(resp.State.Set(ctx, &observed)...)
		case readErr == nil && !exists:
			resp.State.RemoveResource(ctx)
		case IsAPIErrorStatus(readErr, http.StatusNotFound):
			resp.State.RemoveResource(ctx)
		default:
			resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
		}
		detail := fmt.Sprintf("Unable to confirm organization member update: %s", updateErr)
		if readErr != nil && !IsAPIErrorStatus(readErr, http.StatusNotFound) {
			detail = fmt.Sprintf("%s. State reconciliation also failed: %s", detail, readErr)
		}
		if accepted {
			detail = "LiteLLM accepted the update, but its response could not be confirmed. " + detail
		}
		resp.Diagnostics.AddError("Organization Member Update Error", detail)
		return
	}

	observed := data
	exists, readErr := r.readOrganizationMember(ctx, &observed)
	if readErr != nil {
		resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
		resp.Diagnostics.AddError("Organization Member Read-Back Error", fmt.Sprintf("The membership was updated and retained in state, but it could not be verified: %s", readErr))
		return
	}
	if !exists {
		resp.State.RemoveResource(ctx)
		resp.Diagnostics.AddError("Organization Member Missing After Update", "LiteLLM accepted the update request, but the user is no longer present in the organization's members array.")
		return
	}
	if observed.Role.ValueString() != desiredRole || !sameOrganizationMemberBudget(observed.MaxBudgetInOrganization, desiredBudget) {
		resp.Diagnostics.Append(resp.State.Set(ctx, &observed)...)
		resp.Diagnostics.AddError("Organization Member Update Verification Failed", "The authoritative organization member role or nested budget does not match the requested value.")
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &observed)...)
}

func sameOrganizationMemberBudget(observed, planned types.Float64) bool {
	if planned.IsNull() {
		return observed.IsNull()
	}
	return !observed.IsNull() && !observed.IsUnknown() && observed.ValueFloat64() == planned.ValueFloat64()
}

func (r *OrganizationMemberResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var data OrganizationMemberResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}
	deleteRequest, err := buildOrganizationMemberDeleteRequest(&data)
	if err != nil {
		resp.Diagnostics.AddError("Invalid Member Identity", err.Error())
		return
	}
	if err := r.client.DoRequestWithResponse(ctx, http.MethodDelete, "/organization/member_delete", deleteRequest, nil); err != nil {
		if !IsAPIErrorStatus(err, http.StatusNotFound) {
			resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to remove organization member: %s", err))
		}
	}
}

func (r *OrganizationMemberResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	// Only the canonical organization_id:user_id form is accepted. Email lookup
	// imports are intentionally unsupported because v1.98.0 exposes no distinct
	// email import grammar and membership identity is the user_id composite key.
	parts := strings.SplitN(req.ID, ":", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		resp.Diagnostics.AddError(
			"Invalid Import ID",
			fmt.Sprintf("Expected a non-empty import ID in format 'organization_id:user_id', got: %s", req.ID),
		)
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("organization_id"), parts[0])...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("user_id"), parts[1])...)
}
