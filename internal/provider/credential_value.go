package provider

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"reflect"
	"regexp"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var liteLLMCredentialMask = regexp.MustCompile(`^..\*{4}..$`)

var errUnknownCredentialValue = errors.New("credential map contains an unknown value")

// credentialDynamicToJSON converts a DynamicAttribute object to the
// heterogeneous JSON dictionary accepted by LiteLLM.
func credentialDynamicToJSON(value types.Dynamic) (map[string]interface{}, error) {
	if value.IsNull() {
		return nil, nil
	}
	if value.IsUnknown() || value.UnderlyingValue() == nil {
		return nil, errUnknownCredentialValue
	}
	converted, err := credentialAttrToJSON(value.UnderlyingValue())
	if err != nil {
		return nil, err
	}
	result, ok := converted.(map[string]interface{})
	if !ok {
		return nil, errors.New("credential value must be an object")
	}
	return result, nil
}

// credentialMapToJSON accepts the former map(string) state representation for
// focused compatibility tests and the v0 state upgrader.
func credentialMapToJSON(value types.Map) (map[string]interface{}, error) {
	if value.IsNull() {
		return nil, nil
	}
	if value.IsUnknown() {
		return nil, errUnknownCredentialValue
	}
	result := make(map[string]interface{}, len(value.Elements()))
	for key, element := range value.Elements() {
		converted, err := credentialAttrToJSON(element)
		if err != nil {
			return nil, err
		}
		result[key] = converted
	}
	return result, nil
}

func credentialAttrToJSON(value attr.Value) (interface{}, error) {
	if value == nil || value.IsNull() {
		return nil, nil
	}
	if value.IsUnknown() {
		return nil, errUnknownCredentialValue
	}

	switch typed := value.(type) {
	case types.Dynamic:
		underlying := typed.UnderlyingValue()
		if underlying == nil {
			return nil, nil
		}
		return credentialAttrToJSON(underlying)
	case types.String:
		return typed.ValueString(), nil
	case types.Bool:
		return typed.ValueBool(), nil
	case types.Int64:
		return typed.ValueInt64(), nil
	case types.Int32:
		return typed.ValueInt32(), nil
	case types.Float64:
		return typed.ValueFloat64(), nil
	case types.Float32:
		return typed.ValueFloat32(), nil
	case types.Number:
		return json.Number(typed.ValueBigFloat().Text('g', -1)), nil
	case types.Map:
		result := make(map[string]interface{}, len(typed.Elements()))
		for key, element := range typed.Elements() {
			converted, err := credentialAttrToJSON(element)
			if err != nil {
				return nil, err
			}
			result[key] = converted
		}
		return result, nil
	case types.Object:
		result := make(map[string]interface{}, len(typed.Attributes()))
		for key, element := range typed.Attributes() {
			converted, err := credentialAttrToJSON(element)
			if err != nil {
				return nil, err
			}
			result[key] = converted
		}
		return result, nil
	case types.List:
		return credentialCollectionToJSON(typed.Elements())
	case types.Set:
		return credentialCollectionToJSON(typed.Elements())
	case types.Tuple:
		return credentialCollectionToJSON(typed.Elements())
	default:
		return nil, errors.New("credential map contains an unsupported Terraform value type")
	}
}

func credentialCollectionToJSON(elements []attr.Value) ([]interface{}, error) {
	result := make([]interface{}, len(elements))
	for index, element := range elements {
		converted, err := credentialAttrToJSON(element)
		if err != nil {
			return nil, err
		}
		result[index] = converted
	}
	return result, nil
}

func credentialJSONToDynamic(value map[string]interface{}) (types.Dynamic, error) {
	converted, err := credentialJSONToAttr(value)
	if err != nil {
		return types.DynamicNull(), err
	}
	return types.DynamicValue(converted), nil
}

func credentialJSONToAttr(value interface{}) (attr.Value, error) {
	switch typed := value.(type) {
	case nil:
		return types.DynamicNull(), nil
	case string:
		return types.StringValue(typed), nil
	case bool:
		return types.BoolValue(typed), nil
	case json.Number:
		number, _, err := big.ParseFloat(typed.String(), 10, 256, big.ToNearestEven)
		if err != nil {
			return nil, errors.New("credential response contains an invalid number")
		}
		return types.NumberValue(number), nil
	case float64:
		return types.NumberValue(big.NewFloat(typed)), nil
	case map[string]interface{}:
		values := make(map[string]attr.Value, len(typed))
		typesByName := make(map[string]attr.Type, len(typed))
		for key, item := range typed {
			converted, err := credentialJSONToAttr(item)
			if err != nil {
				return nil, err
			}
			values[key] = converted
			typesByName[key] = converted.Type(context.Background())
		}
		result, diagnostics := types.ObjectValue(typesByName, values)
		if diagnostics.HasError() {
			return nil, errors.New("credential response object could not be represented in Terraform state")
		}
		return result, nil
	case []interface{}:
		values := make([]attr.Value, len(typed))
		typesByIndex := make([]attr.Type, len(typed))
		for index, item := range typed {
			converted, err := credentialJSONToAttr(item)
			if err != nil {
				return nil, err
			}
			values[index] = converted
			typesByIndex[index] = converted.Type(context.Background())
		}
		result, diagnostics := types.TupleValue(typesByIndex, values)
		if diagnostics.HasError() {
			return nil, errors.New("credential response array could not be represented in Terraform state")
		}
		return result, nil
	default:
		return nil, errors.New("credential response contains an unsupported JSON value")
	}
}

// reconcileCredentialMap returns only leaves already owned in prior state.
// API-added keys are deliberately excluded. For credential_values, a LiteLLM
// mask is replaced only when it exactly matches the mask of that same prior
// owned leaf.
func reconcileCredentialMap(remote map[string]interface{}, prior types.Dynamic, masked bool) (types.Dynamic, error) {
	if prior.IsNull() {
		return types.DynamicNull(), nil
	}
	if prior.IsUnknown() {
		if masked && len(remote) != 0 {
			return types.DynamicUnknown(), errors.New("credential value ownership cannot be reconstructed from LiteLLM's masked response; re-import metadata-only and then configure each known credential_values key explicitly")
		}
		return credentialJSONToDynamic(remote)
	}

	priorJSON, err := credentialDynamicToJSON(prior)
	if err != nil {
		return prior, err
	}
	reconciled, err := reconcileCredentialObject(remote, priorJSON, masked)
	if err != nil {
		return prior, err
	}
	return credentialJSONToDynamicPreservingPrior(reconciled, prior)
}

func credentialJSONToDynamicPreservingPrior(value map[string]interface{}, prior types.Dynamic) (types.Dynamic, error) {
	converted, err := credentialJSONToAttrPreservingPrior(value, prior.UnderlyingValue())
	if err != nil {
		return types.DynamicNull(), err
	}
	return types.DynamicValue(converted), nil
}

func credentialJSONToAttrPreservingPrior(value interface{}, prior attr.Value) (attr.Value, error) {
	if prior != nil && !prior.IsNull() && !prior.IsUnknown() {
		priorJSON, err := credentialAttrToJSON(prior)
		if err == nil && reflect.DeepEqual(value, priorJSON) {
			return prior, nil
		}
	}

	switch typedPrior := prior.(type) {
	case types.Dynamic:
		return credentialJSONToAttrPreservingPrior(value, typedPrior.UnderlyingValue())
	case types.Object:
		object, ok := value.(map[string]interface{})
		if !ok {
			break
		}
		values := make(map[string]attr.Value, len(object))
		typesByName := make(map[string]attr.Type, len(object))
		for key, item := range object {
			converted, err := credentialJSONToAttrPreservingPrior(item, typedPrior.Attributes()[key])
			if err != nil {
				return nil, err
			}
			values[key] = converted
			typesByName[key] = converted.Type(context.Background())
		}
		result, diagnostics := types.ObjectValue(typesByName, values)
		if !diagnostics.HasError() {
			return result, nil
		}
	case types.Map:
		object, ok := value.(map[string]interface{})
		if !ok {
			break
		}
		values := make(map[string]attr.Value, len(object))
		for key, item := range object {
			converted, err := credentialJSONToAttrPreservingPrior(item, typedPrior.Elements()[key])
			if err != nil {
				return nil, err
			}
			values[key] = converted
		}
		result, diagnostics := types.MapValue(typedPrior.ElementType(context.Background()), values)
		if !diagnostics.HasError() {
			return result, nil
		}
	case types.List:
		array, ok := value.([]interface{})
		if !ok {
			break
		}
		values := make([]attr.Value, len(array))
		priorElements := typedPrior.Elements()
		for index, item := range array {
			var priorElement attr.Value
			if index < len(priorElements) {
				priorElement = priorElements[index]
			}
			converted, err := credentialJSONToAttrPreservingPrior(item, priorElement)
			if err != nil {
				return nil, err
			}
			values[index] = converted
		}
		result, diagnostics := types.ListValue(typedPrior.ElementType(context.Background()), values)
		if !diagnostics.HasError() {
			return result, nil
		}
	case types.Set:
		array, ok := value.([]interface{})
		if !ok {
			break
		}
		values := make([]attr.Value, len(array))
		for index, item := range array {
			converted, err := credentialJSONToAttr(item)
			if err != nil {
				return nil, err
			}
			values[index] = converted
		}
		result, diagnostics := types.SetValue(typedPrior.ElementType(context.Background()), values)
		if !diagnostics.HasError() {
			return result, nil
		}
	case types.Tuple:
		array, ok := value.([]interface{})
		if !ok {
			break
		}
		values := make([]attr.Value, len(array))
		typesByIndex := make([]attr.Type, len(array))
		priorElements := typedPrior.Elements()
		for index, item := range array {
			var priorElement attr.Value
			if index < len(priorElements) {
				priorElement = priorElements[index]
			}
			converted, err := credentialJSONToAttrPreservingPrior(item, priorElement)
			if err != nil {
				return nil, err
			}
			values[index] = converted
			typesByIndex[index] = converted.Type(context.Background())
		}
		result, diagnostics := types.TupleValue(typesByIndex, values)
		if !diagnostics.HasError() {
			return result, nil
		}
	}
	return credentialJSONToAttr(value)
}

func reconcileCredentialObject(remote, prior map[string]interface{}, maskingActive bool) (map[string]interface{}, error) {
	result := make(map[string]interface{}, len(prior))
	for key, priorValue := range prior {
		remoteValue, exists := remote[key]
		if !exists {
			continue
		}
		reconciled, err := reconcileCredentialValue(remoteValue, priorValue, credentialChildMasking(maskingActive, key, remoteValue))
		if err != nil {
			return nil, err
		}
		result[key] = reconciled
	}
	return result, nil
}

func reconcileCredentialValue(remote, prior interface{}, maskMode credentialMaskMode) (interface{}, error) {
	if maskMode == credentialMaskScalar {
		remoteString, remoteIsString := remote.(string)
		priorString, priorIsString := prior.(string)
		if remoteIsString {
			if priorIsString && !isLiteLLMCredentialMask(priorString) && remoteString == maskLiteLLMCredentialString(priorString) {
				return priorString, nil
			}
			if isLiteLLMCredentialMask(remoteString) {
				return nil, errors.New("LiteLLM returned a masked credential leaf that does not correspond to prior owned state; restore the known value in configuration before refreshing")
			}
		}
		return remote, nil
	}

	remoteObject, remoteIsObject := remote.(map[string]interface{})
	priorObject, priorIsObject := prior.(map[string]interface{})
	if remoteIsObject && priorIsObject {
		return reconcileCredentialObject(remoteObject, priorObject, maskMode == credentialMaskObject)
	}
	return remote, nil
}

type credentialMaskMode uint8

const (
	credentialMaskNone credentialMaskMode = iota
	credentialMaskScalar
	credentialMaskObject
)

func credentialChildMasking(active bool, key string, value interface{}) credentialMaskMode {
	if !active || !isLiteLLMSensitiveCredentialKey(key) {
		return credentialMaskNone
	}
	if _, ok := value.(map[string]interface{}); ok {
		return credentialMaskObject
	}
	if _, ok := value.(string); ok {
		return credentialMaskScalar
	}
	return credentialMaskNone
}

func isLiteLLMSensitiveCredentialKey(key string) bool {
	key = strings.ToLower(key)
	for _, fragment := range []string{
		"authorization", "token", "key", "secret", "vertex_credentials", "credentials", "password", "passwd",
	} {
		if strings.Contains(key, fragment) {
			return true
		}
	}
	return false
}

func isLiteLLMCredentialMask(value string) bool {
	return value == "*****" || liteLLMCredentialMask.MatchString(value)
}

func maskLiteLLMCredentialString(value string) string {
	runes := []rune(value)
	if len(runes) <= 4 {
		return "*****"
	}
	return string(runes[:2]) + "****" + string(runes[len(runes)-2:])
}

// hydrateCredentialPatch preserves API-added nested keys inside an owned
// top-level value while applying additions, changes, and nested removals from
// the planned value. Top-level removals are handled by replacement planning.
func hydrateCredentialPatch(remote, prior, desired map[string]interface{}, masked bool) (map[string]interface{}, error) {
	result := make(map[string]interface{}, len(desired))
	for key, desiredValue := range desired {
		priorValue, wasOwned := prior[key]
		remoteValue, existsRemote := remote[key]
		if !wasOwned || !existsRemote {
			result[key] = desiredValue
			continue
		}
		merged, err := mergeCredentialNestedValue(
			remoteValue,
			priorValue,
			desiredValue,
			credentialChildMasking(masked, key, remoteValue),
		)
		if err != nil {
			return nil, err
		}
		result[key] = merged
	}
	return result, nil
}

func mergeCredentialNestedValue(remote, prior, desired interface{}, maskMode credentialMaskMode) (interface{}, error) {
	remoteObject, remoteIsObject := remote.(map[string]interface{})
	priorObject, priorIsObject := prior.(map[string]interface{})
	desiredObject, desiredIsObject := desired.(map[string]interface{})
	if !remoteIsObject || !priorIsObject || !desiredIsObject {
		return desired, nil
	}

	result := make(map[string]interface{}, len(remoteObject)+len(desiredObject))
	for key, desiredValue := range desiredObject {
		priorValue, wasOwned := priorObject[key]
		remoteValue, existsRemote := remoteObject[key]
		if !wasOwned || !existsRemote {
			result[key] = desiredValue
			continue
		}
		childMode := credentialChildMasking(maskMode == credentialMaskObject, key, remoteValue)
		merged, err := mergeCredentialNestedValue(remoteValue, priorValue, desiredValue, childMode)
		if err != nil {
			return nil, err
		}
		result[key] = merged
	}
	for key, remoteValue := range remoteObject {
		if _, desiredNow := desiredObject[key]; desiredNow {
			continue
		}
		if _, wasOwned := priorObject[key]; wasOwned {
			continue
		}
		childMode := credentialChildMasking(maskMode == credentialMaskObject, key, remoteValue)
		if containsUnownedCredentialMask(remoteValue, childMode) {
			return nil, errors.New("an API-added nested credential value is masked and cannot be preserved safely during update")
		}
		result[key] = remoteValue
	}
	return result, nil
}

func containsUnownedCredentialMask(value interface{}, maskMode credentialMaskMode) bool {
	if maskMode == credentialMaskScalar {
		text, ok := value.(string)
		return ok && isLiteLLMCredentialMask(text)
	}
	if maskMode != credentialMaskObject {
		return false
	}
	object, ok := value.(map[string]interface{})
	if !ok {
		return false
	}
	for key, child := range object {
		if containsUnownedCredentialMask(child, credentialChildMasking(true, key, child)) {
			return true
		}
	}
	return false
}
