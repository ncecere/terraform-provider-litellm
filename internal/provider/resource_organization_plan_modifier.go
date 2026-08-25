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
	return "Replaces the organization when a Terraform-owned per-model numeric key is removed because LiteLLM only merges organization metadata."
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

	if !req.ConfigValue.IsNull() {
		keys := make([]string, 0, len(req.ConfigValue.Elements()))
		for key := range req.ConfigValue.Elements() {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		encoded, err := json.Marshal(keys)
		if err != nil {
			resp.Diagnostics.AddAttributeError(req.Path, "Unable to Track Organization Numeric Map Ownership", "The provider could not encode private per-model key ownership.")
			return
		}
		resp.Diagnostics.Append(resp.Private.SetKey(ctx, m.privateKey, encoded)...)
	}

	if req.State.Raw.IsNull() || req.StateValue.IsNull() || req.StateValue.IsUnknown() {
		return
	}

	configuredKeys := map[string]struct{}{}
	if !req.ConfigValue.IsNull() {
		for key := range req.ConfigValue.Elements() {
			configuredKeys[key] = struct{}{}
		}
	}
	if hasOwnership {
		for _, key := range ownedKeys {
			if _, stillConfigured := configuredKeys[key]; stillConfigured {
				continue
			}
			if _, stillVisible := req.StateValue.Elements()[key]; stillVisible {
				resp.PlanValue = types.MapUnknown(types.Int64Type)
				resp.RequiresReplace = true
				return
			}
		}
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
