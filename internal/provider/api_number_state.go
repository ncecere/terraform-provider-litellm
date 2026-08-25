package provider

import (
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const numericImportedPrivateKey = "numeric_imported_v1"

// updateInt64FromAPI applies one response field to Terraform state. Present
// values are validated even when adoptPresent is false, so a malformed API
// value can never be mistaken for an unowned default. Explicit null always
// clears state; clearAbsent controls whether omission also represents a clear.
func updateInt64FromAPI(target *types.Int64, object map[string]interface{}, clearAbsent, adoptPresent bool, path ...string) error {
	value, presence, err := apiInt64At(object, path...)
	if err != nil {
		return err
	}
	switch presence {
	case apiValuePresent:
		if adoptPresent {
			*target = types.Int64Value(value)
		} else if target.IsUnknown() {
			*target = types.Int64Null()
		}
	case apiValueNull:
		*target = types.Int64Null()
	case apiValueAbsent:
		if clearAbsent || target.IsUnknown() {
			*target = types.Int64Null()
		}
	}
	return nil
}

func updateFloat64FromAPI(target *types.Float64, object map[string]interface{}, clearAbsent, adoptPresent bool, path ...string) error {
	value, presence, err := apiFloat64At(object, path...)
	if err != nil {
		return err
	}
	switch presence {
	case apiValuePresent:
		if adoptPresent {
			*target = types.Float64Value(value)
		} else if target.IsUnknown() {
			*target = types.Float64Null()
		}
	case apiValueNull:
		*target = types.Float64Null()
	case apiValueAbsent:
		if clearAbsent || target.IsUnknown() {
			*target = types.Float64Null()
		}
	}
	return nil
}

// Alias helpers preserve existing compatibility reads without flattening a
// response. The first explicitly present (including null) field is
// authoritative; later names are considered only when the earlier field is
// absent.
func updateInt64FromAPIAliases(target *types.Int64, object map[string]interface{}, clearAbsent, adoptPresent bool, fields ...string) error {
	for _, field := range fields {
		_, presence, err := apiValueAt(object, field)
		if err != nil {
			return err
		}
		if presence != apiValueAbsent {
			return updateInt64FromAPI(target, object, false, adoptPresent, field)
		}
	}
	if clearAbsent || target.IsUnknown() {
		*target = types.Int64Null()
	}
	return nil
}

func updateFloat64FromAPIAliases(target *types.Float64, object map[string]interface{}, clearAbsent, adoptPresent bool, fields ...string) error {
	for _, field := range fields {
		_, presence, err := apiValueAt(object, field)
		if err != nil {
			return err
		}
		if presence != apiValueAbsent {
			return updateFloat64FromAPI(target, object, false, adoptPresent, field)
		}
	}
	if clearAbsent || target.IsUnknown() {
		*target = types.Float64Null()
	}
	return nil
}

func updateInt64MapFromAPI(target *types.Map, object map[string]interface{}, clearAbsent, adoptPresent bool, path ...string) error {
	values, presence, err := apiInt64MapAt(object, path...)
	if err != nil {
		return err
	}
	switch presence {
	case apiValuePresent:
		if !adoptPresent {
			if target.IsUnknown() {
				*target = types.MapNull(types.Int64Type)
			}
			return nil
		}
		mapped := make(map[string]attr.Value, len(values))
		for name, value := range values {
			mapped[name] = types.Int64Value(value)
		}
		result, diagnostics := types.MapValue(types.Int64Type, mapped)
		if diagnostics.HasError() {
			return fmt.Errorf("invalid numeric response field %q: cannot build exact integer map state", strings.Join(path, "."))
		}
		*target = result
	case apiValueNull:
		if adoptPresent || target.IsUnknown() {
			*target = types.MapNull(types.Int64Type)
		}
	case apiValueAbsent:
		if clearAbsent || target.IsUnknown() {
			*target = types.MapNull(types.Int64Type)
		}
	}
	return nil
}

func updateFloat64MapFromAPI(target *types.Map, object map[string]interface{}, clearAbsent, adoptPresent bool, path ...string) error {
	values, presence, err := apiFloat64MapAt(object, path...)
	if err != nil {
		return err
	}
	switch presence {
	case apiValuePresent:
		if !adoptPresent {
			if target.IsUnknown() {
				*target = types.MapNull(types.Float64Type)
			}
			return nil
		}
		mapped := make(map[string]attr.Value, len(values))
		for name, value := range values {
			mapped[name] = types.Float64Value(value)
		}
		result, diagnostics := types.MapValue(types.Float64Type, mapped)
		if diagnostics.HasError() {
			return fmt.Errorf("invalid numeric response field %q: cannot build finite number map state", strings.Join(path, "."))
		}
		*target = result
	case apiValueNull:
		if adoptPresent || target.IsUnknown() {
			*target = types.MapNull(types.Float64Type)
		}
	case apiValueAbsent:
		if clearAbsent || target.IsUnknown() {
			*target = types.MapNull(types.Float64Type)
		}
	}
	return nil
}
