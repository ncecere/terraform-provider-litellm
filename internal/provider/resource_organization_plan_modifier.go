package provider

import (
	"context"
	"encoding/json"
	"sort"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const (
	organizationModelRPMOwnedPrivateKey = "organization_model_rpm_owned_keys_v1"
	organizationModelTPMOwnedPrivateKey = "organization_model_tpm_owned_keys_v1"
)

type organizationNumericMapRemovalModifier struct {
	privateKey string
}

var _ planmodifier.Map = organizationNumericMapRemovalModifier{}

func (organizationNumericMapRemovalModifier) Description(context.Context) string {
	return "Blocks removal of a Terraform-owned per-model numeric key because LiteLLM only merges organization metadata and replacement would cascade destructively."
}

func (m organizationNumericMapRemovalModifier) MarkdownDescription(ctx context.Context) string {
	return m.Description(ctx)
}

func (m organizationNumericMapRemovalModifier) PlanModifyMap(ctx context.Context, req planmodifier.MapRequest, resp *planmodifier.MapResponse) {
	if req.ConfigValue.IsUnknown() {
		return
	}

	ownedKeys, hasOwnership := organizationOwnedNumericMapKeys(ctx, req, resp, m.privateKey)
	if resp.Diagnostics.HasError() {
		return
	}

	configuredKeys := map[string]struct{}{}
	configuredKeyList := make([]string, 0, len(req.ConfigValue.Elements()))
	if !req.ConfigValue.IsNull() {
		for key := range req.ConfigValue.Elements() {
			configuredKeys[key] = struct{}{}
			configuredKeyList = append(configuredKeyList, key)
		}
	}
	if !req.State.Raw.IsNull() && !req.StateValue.IsNull() && !req.StateValue.IsUnknown() && hasOwnership {
		for _, key := range ownedKeys {
			if _, stillConfigured := configuredKeys[key]; stillConfigured {
				continue
			}
			resp.Diagnostics.AddAttributeError(
				req.Path,
				"Unsafe Organization Per-Model Limit Removal",
				"LiteLLM v1.98 only merges organization per-model limit maps, so it cannot remove a Terraform-owned key in place. Automatically replacing or deleting the organization would cascade deletion to its teams, memberships, and keys. The provider blocked this plan without calling LiteLLM or changing state. Restore the removed key in configuration; if removal is required, perform and verify a separately coordinated migration outside this resource, then refresh or import the surviving organization.",
			)
			return
		}
	}

	if !req.ConfigValue.IsNull() {
		sort.Strings(configuredKeyList)
		encoded, err := json.Marshal(configuredKeyList)
		if err != nil {
			resp.Diagnostics.AddAttributeError(req.Path, "Unable to Track Organization Numeric Map Ownership", "The provider could not encode private per-model key ownership.")
			return
		}
		resp.Diagnostics.Append(resp.Private.SetKey(ctx, m.privateKey, encoded)...)
	}

	if req.State.Raw.IsNull() || req.StateValue.IsNull() || req.StateValue.IsUnknown() {
		return
	}

	merged := make(map[string]attr.Value, len(req.StateValue.Elements())+len(req.ConfigValue.Elements()))
	for key, value := range req.StateValue.Elements() {
		merged[key] = value
	}
	if !req.ConfigValue.IsNull() {
		for key, value := range req.ConfigValue.Elements() {
			merged[key] = value
		}
	}
	value, diagnostics := types.MapValue(types.Int64Type, merged)
	resp.Diagnostics.Append(diagnostics...)
	if !resp.Diagnostics.HasError() {
		resp.PlanValue = value
	}
}

func organizationOwnedNumericMapKeys(ctx context.Context, req planmodifier.MapRequest, resp *planmodifier.MapResponse, privateKey string) ([]string, bool) {
	encoded, diagnostics := req.Private.GetKey(ctx, privateKey)
	resp.Diagnostics.Append(diagnostics...)
	if resp.Diagnostics.HasError() || len(encoded) == 0 {
		return nil, false
	}
	var keys []string
	if err := decodeJSONUseNumber(encoded, &keys); err != nil {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid Organization Numeric Map Ownership", "The provider could not decode its private per-model key ownership marker.")
		return nil, false
	}
	return keys, true
}
