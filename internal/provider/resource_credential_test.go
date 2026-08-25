package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	resourceschema "github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

func credentialTestSchema(t *testing.T) resourceschema.Schema {
	t.Helper()
	var response resource.SchemaResponse
	(&CredentialResource{}).Schema(context.Background(), resource.SchemaRequest{}, &response)
	if response.Diagnostics.HasError() {
		t.Fatalf("schema diagnostics: %v", response.Diagnostics)
	}
	return response.Schema
}

func credentialTestDynamic(t *testing.T, value map[string]interface{}) types.Dynamic {
	t.Helper()
	result, err := credentialJSONToDynamic(value)
	if err != nil {
		t.Fatalf("build dynamic credential object: %v", err)
	}
	return result
}

func credentialTestModel(t *testing.T, name string, info, values map[string]interface{}) CredentialResourceModel {
	t.Helper()
	model := CredentialResourceModel{
		ID:               types.StringValue(name),
		CredentialName:   types.StringValue(name),
		ModelID:          types.StringNull(),
		CredentialInfo:   types.DynamicNull(),
		CredentialValues: types.DynamicNull(),
	}
	if info != nil {
		model.CredentialInfo = credentialTestDynamic(t, info)
	}
	if values != nil {
		model.CredentialValues = credentialTestDynamic(t, values)
	}
	return model
}

func credentialTestState(t *testing.T, schema resourceschema.Schema, model CredentialResourceModel) tfsdk.State {
	t.Helper()
	state := tfsdk.State{Raw: tftypes.NewValue(schema.Type().TerraformType(context.Background()), nil), Schema: schema}
	if diagnostics := state.Set(context.Background(), &model); diagnostics.HasError() {
		t.Fatalf("set credential state: %v", diagnostics)
	}
	return state
}

func credentialTestPlan(t *testing.T, schema resourceschema.Schema, model CredentialResourceModel) tfsdk.Plan {
	t.Helper()
	plan := tfsdk.Plan{Raw: tftypes.NewValue(schema.Type().TerraformType(context.Background()), nil), Schema: schema}
	if diagnostics := plan.Set(context.Background(), &model); diagnostics.HasError() {
		t.Fatalf("set credential plan: %v", diagnostics)
	}
	return plan
}

func credentialTestConfig(t *testing.T, schema resourceschema.Schema, model CredentialResourceModel) tfsdk.Config {
	t.Helper()
	state := credentialTestState(t, schema, model)
	return tfsdk.Config{Raw: state.Raw, Schema: schema}
}

func TestCredentialSchemaPreservesSurfaceAndSupportsHeterogeneousObjects(t *testing.T) {
	t.Parallel()
	schema := credentialTestSchema(t)
	if schema.Version != 1 {
		t.Fatalf("schema version = %d, want 1", schema.Version)
	}
	for _, name := range []string{"id", "credential_name", "model_id", "credential_info", "credential_values"} {
		if _, ok := schema.Attributes[name]; !ok {
			t.Fatalf("credential schema missing %q", name)
		}
	}
	info, ok := schema.Attributes["credential_info"].(resourceschema.DynamicAttribute)
	if !ok || !info.Optional {
		t.Fatalf("credential_info = %#v, want optional dynamic compatibility attribute", schema.Attributes["credential_info"])
	}
	values, ok := schema.Attributes["credential_values"].(resourceschema.DynamicAttribute)
	if !ok || !values.Optional || !values.Sensitive {
		t.Fatalf("credential_values = %#v, want optional sensitive dynamic attribute", schema.Attributes["credential_values"])
	}

	model := credentialTestModel(t, "heterogeneous", map[string]interface{}{
		"enabled": true,
		"retries": json.Number("3"),
		"labels":  []interface{}{"prod", json.Number("2")},
	}, map[string]interface{}{
		"api_key": "sk-value",
		"oauth": map[string]interface{}{
			"client_id": "client",
			"enabled":   true,
		},
	})
	request, err := buildCredentialCreateRequest(model)
	if err != nil {
		t.Fatalf("build heterogeneous request: %v", err)
	}
	encoded, err := json.Marshal(request)
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	for _, fragment := range []string{`"enabled":true`, `"retries":3`, `"labels":["prod",2]`, `"client_id":"client"`} {
		if !strings.Contains(string(encoded), fragment) {
			t.Fatalf("heterogeneous request %s missing %s", encoded, fragment)
		}
	}
}

func TestCredentialHeterogeneousObjectsPassProtocolSchemaAndPlan(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	protocolServer := providerserver.NewProtocol6(New("test")())()
	schemaResponse, err := protocolServer.GetProviderSchema(ctx, &tfprotov6.GetProviderSchemaRequest{})
	if err != nil || accessGroupProtocolDiagnosticsHaveError(schemaResponse.Diagnostics) {
		t.Fatalf("get provider schema: err=%v diagnostics=%v", err, schemaResponse.Diagnostics)
	}
	resourceSchema := schemaResponse.ResourceSchemas["litellm_credential"]
	if resourceSchema == nil {
		t.Fatal("litellm_credential protocol schema is missing")
	}

	infoType := tftypes.Object{AttributeTypes: map[string]tftypes.Type{
		"enabled": tftypes.Bool,
		"retries": tftypes.Number,
		"labels":  tftypes.List{ElementType: tftypes.String},
	}}
	info := tftypes.NewValue(infoType, map[string]tftypes.Value{
		"enabled": tftypes.NewValue(tftypes.Bool, true),
		"retries": tftypes.NewValue(tftypes.Number, 3),
		"labels": tftypes.NewValue(tftypes.List{ElementType: tftypes.String}, []tftypes.Value{
			tftypes.NewValue(tftypes.String, "prod"),
		}),
	})
	oauthType := tftypes.Object{AttributeTypes: map[string]tftypes.Type{
		"client_id": tftypes.String,
		"enabled":   tftypes.Bool,
	}}
	valuesType := tftypes.Object{AttributeTypes: map[string]tftypes.Type{
		"api_key": tftypes.String,
		"oauth":   oauthType,
	}}
	values := tftypes.NewValue(valuesType, map[string]tftypes.Value{
		"api_key": tftypes.NewValue(tftypes.String, "sk-secret"),
		"oauth": tftypes.NewValue(oauthType, map[string]tftypes.Value{
			"client_id": tftypes.NewValue(tftypes.String, "client"),
			"enabled":   tftypes.NewValue(tftypes.Bool, true),
		}),
	})
	resourceValue := func(id interface{}) tftypes.Value {
		return tftypes.NewValue(resourceSchema.ValueType(), map[string]tftypes.Value{
			"id":                tftypes.NewValue(tftypes.String, id),
			"credential_name":   tftypes.NewValue(tftypes.String, "heterogeneous"),
			"model_id":          tftypes.NewValue(tftypes.String, nil),
			"credential_info":   info,
			"credential_values": values,
		})
	}
	config := accessGroupProtocolDynamicValue(t, resourceSchema, resourceValue(nil))
	proposed := accessGroupProtocolDynamicValue(t, resourceSchema, resourceValue(tftypes.UnknownValue))
	validationResponse, err := protocolServer.ValidateResourceConfig(ctx, &tfprotov6.ValidateResourceConfigRequest{
		TypeName: "litellm_credential", Config: config,
	})
	if err != nil || accessGroupProtocolDiagnosticsHaveError(validationResponse.Diagnostics) {
		t.Fatalf("validate heterogeneous config: err=%v diagnostics=%v", err, validationResponse.Diagnostics)
	}
	planResponse, err := protocolServer.PlanResourceChange(ctx, &tfprotov6.PlanResourceChangeRequest{
		TypeName:         "litellm_credential",
		Config:           config,
		PriorState:       accessGroupProtocolDynamicValue(t, resourceSchema, tftypes.NewValue(resourceSchema.ValueType(), nil)),
		ProposedNewState: proposed,
	})
	if err != nil || accessGroupProtocolDiagnosticsHaveError(planResponse.Diagnostics) {
		t.Fatalf("plan heterogeneous config: err=%v diagnostics=%v", err, planResponse.Diagnostics)
	}
}

func TestCredentialCreateAlternativesAndReplacementPlan(t *testing.T) {
	t.Parallel()
	schema := credentialTestSchema(t)
	base := credentialTestModel(t, "plan", map[string]interface{}{}, nil)
	base.ID = types.StringUnknown()

	createCases := []struct {
		name      string
		model     CredentialResourceModel
		wantError bool
	}{
		{"credential values", func() CredentialResourceModel {
			m := base
			m.CredentialValues = credentialTestDynamic(t, map[string]interface{}{"api_key": "secret"})
			return m
		}(), false},
		{"model id", func() CredentialResourceModel { m := base; m.ModelID = types.StringValue("model-1"); return m }(), false},
		{"model id and explicit empty values", func() CredentialResourceModel {
			m := base
			m.ModelID = types.StringValue("model-1")
			m.CredentialValues = credentialTestDynamic(t, map[string]interface{}{})
			return m
		}(), false},
		{"neither", base, true},
		{"both non-empty", func() CredentialResourceModel {
			m := base
			m.ModelID = types.StringValue("model-1")
			m.CredentialValues = credentialTestDynamic(t, map[string]interface{}{"api_key": "secret"})
			return m
		}(), true},
	}
	for _, test := range createCases {
		t.Run("create "+test.name, func(t *testing.T) {
			plan := credentialTestPlan(t, schema, test.model)
			response := &resource.ModifyPlanResponse{Plan: plan}
			(&CredentialResource{}).ModifyPlan(context.Background(), resource.ModifyPlanRequest{
				State:  tfsdk.State{Raw: tftypes.NewValue(schema.Type().TerraformType(context.Background()), nil), Schema: schema},
				Plan:   plan,
				Config: credentialTestConfig(t, schema, test.model),
			}, response)
			if response.Diagnostics.HasError() != test.wantError {
				t.Fatalf("diagnostics = %v, want error %t", response.Diagnostics, test.wantError)
			}
		})
	}

	stateModel := credentialTestModel(t, "plan", map[string]interface{}{
		"env": "prod",
		"nested": map[string]interface{}{
			"keep":   "yes",
			"remove": "old",
		},
	}, map[string]interface{}{"api_key": "secret", "endpoint": "old"})
	stateModel.ModelID = types.StringValue("legacy-model")
	state := credentialTestState(t, schema, stateModel)

	updateCases := []struct {
		name        string
		model       CredentialResourceModel
		wantReplace string
	}{
		{"unchanged legacy both", stateModel, ""},
		{"model changed", func() CredentialResourceModel { m := stateModel; m.ModelID = types.StringValue("new-model"); return m }(), "model_id"},
		{"model removed", func() CredentialResourceModel { m := stateModel; m.ModelID = types.StringNull(); return m }(), "model_id"},
		{"info value changed", func() CredentialResourceModel {
			m := stateModel
			m.CredentialInfo = credentialTestDynamic(t, map[string]interface{}{"env": "stage", "nested": map[string]interface{}{"keep": "yes", "remove": "old"}})
			return m
		}(), ""},
		{"nested info key removed", func() CredentialResourceModel {
			m := stateModel
			m.CredentialInfo = credentialTestDynamic(t, map[string]interface{}{"env": "prod", "nested": map[string]interface{}{"keep": "yes"}})
			return m
		}(), ""},
		{"top info key removed", func() CredentialResourceModel {
			m := stateModel
			m.CredentialInfo = credentialTestDynamic(t, map[string]interface{}{"env": "prod"})
			return m
		}(), "credential_info"},
		{"top values key removed", func() CredentialResourceModel {
			m := stateModel
			m.CredentialValues = credentialTestDynamic(t, map[string]interface{}{"api_key": "secret"})
			return m
		}(), "credential_values"},
		{"explicit empty values", func() CredentialResourceModel {
			m := stateModel
			m.CredentialValues = credentialTestDynamic(t, map[string]interface{}{})
			return m
		}(), "credential_values"},
	}
	for _, test := range updateCases {
		t.Run("update "+test.name, func(t *testing.T) {
			plan := credentialTestPlan(t, schema, test.model)
			response := &resource.ModifyPlanResponse{Plan: plan}
			(&CredentialResource{}).ModifyPlan(context.Background(), resource.ModifyPlanRequest{
				State: state, Plan: plan, Config: credentialTestConfig(t, schema, test.model),
			}, response)
			if response.Diagnostics.HasError() {
				t.Fatalf("diagnostics: %v", response.Diagnostics)
			}
			got := ""
			if len(response.RequiresReplace) != 0 {
				got = response.RequiresReplace[0].String()
			}
			if got != test.wantReplace {
				t.Fatalf("replacement = %q (%v), want %q", got, response.RequiresReplace, test.wantReplace)
			}
		})
	}

	valuesOnlyModel := credentialTestModel(t, "plan", map[string]interface{}{}, map[string]interface{}{"api_key": "secret"})
	valuesOnlyState := credentialTestState(t, schema, valuesOnlyModel)
	invalidBoth := valuesOnlyModel
	invalidBoth.ModelID = types.StringValue("new-model")
	invalidPlan := credentialTestPlan(t, schema, invalidBoth)
	invalidResponse := &resource.ModifyPlanResponse{Plan: invalidPlan}
	(&CredentialResource{}).ModifyPlan(context.Background(), resource.ModifyPlanRequest{
		State: valuesOnlyState, Plan: invalidPlan, Config: credentialTestConfig(t, schema, invalidBoth),
	}, invalidResponse)
	if !invalidResponse.Diagnostics.HasError() {
		t.Fatal("an existing values-only credential accepted a second create source")
	}

	cleared := valuesOnlyModel
	cleared.CredentialValues = credentialTestDynamic(t, map[string]interface{}{})
	clearPlan := credentialTestPlan(t, schema, cleared)
	clearResponse := &resource.ModifyPlanResponse{Plan: clearPlan}
	(&CredentialResource{}).ModifyPlan(context.Background(), resource.ModifyPlanRequest{
		State: valuesOnlyState, Plan: clearPlan, Config: credentialTestConfig(t, schema, cleared),
	}, clearResponse)
	if !clearResponse.Diagnostics.HasError() {
		t.Fatal("a replacement with no valid create source was accepted")
	}

	importedModel := credentialTestModel(t, "imported", map[string]interface{}{"env": "prod"}, nil)
	importedState := credentialTestState(t, schema, importedModel)
	importedPlan := credentialTestPlan(t, schema, importedModel)
	importedResponse := &resource.ModifyPlanResponse{Plan: importedPlan}
	(&CredentialResource{}).ModifyPlan(context.Background(), resource.ModifyPlanRequest{
		State: importedState, Plan: importedPlan, Config: credentialTestConfig(t, schema, importedModel),
	}, importedResponse)
	if importedResponse.Diagnostics.HasError() || len(importedResponse.RequiresReplace) != 0 {
		t.Fatalf("unchanged metadata-only import planned replacement: diagnostics=%v paths=%v", importedResponse.Diagnostics, importedResponse.RequiresReplace)
	}
}

func TestCredentialCreateAlternativesSendExactBodies(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		modelID    string
		values     map[string]interface{}
		wantModel  bool
		wantValues bool
	}{
		{"values", "", map[string]interface{}{"api_key": "sk-secret"}, false, true},
		{"model", "model-1", nil, true, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var postBody map[string]interface{}
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				writer.Header().Set("Content-Type", "application/json")
				switch request.Method {
				case http.MethodPost:
					if err := json.NewDecoder(request.Body).Decode(&postBody); err != nil {
						t.Errorf("decode POST: %v", err)
					}
					_, _ = writer.Write([]byte(`{"success":true}`))
				case http.MethodGet:
					_, _ = writer.Write([]byte(`{"credential_name":"create","credential_info":{},"credential_values":{"api_key":"sk****et"}}`))
				default:
					http.NotFound(writer, request)
				}
			}))
			defer server.Close()

			model := credentialTestModel(t, "create", map[string]interface{}{}, test.values)
			model.ID = types.StringUnknown()
			if test.modelID != "" {
				model.ModelID = types.StringValue(test.modelID)
			}
			schema := credentialTestSchema(t)
			plan := credentialTestPlan(t, schema, model)
			response := &resource.CreateResponse{State: tfsdk.State{Raw: plan.Raw, Schema: schema}}
			credential := &CredentialResource{client: &Client{APIBase: server.URL, APIKey: "admin", HTTPClient: server.Client()}}
			credential.Create(context.Background(), resource.CreateRequest{Plan: plan}, response)
			if response.Diagnostics.HasError() {
				t.Fatalf("create diagnostics: %v", response.Diagnostics)
			}
			_, gotModel := postBody["model_id"]
			_, gotValues := postBody["credential_values"]
			if gotModel != test.wantModel || gotValues != test.wantValues {
				t.Fatalf("POST body = %#v", postBody)
			}
			if info, ok := postBody["credential_info"].(map[string]interface{}); !ok || len(info) != 0 {
				t.Fatalf("credential_info required empty object missing: %#v", postBody)
			}
			var state CredentialResourceModel
			if diagnostics := response.State.Get(context.Background(), &state); diagnostics.HasError() {
				t.Fatalf("decode state: %v", diagnostics)
			}
			if state.ID.ValueString() != "create" {
				t.Fatalf("state ID = %q", state.ID.ValueString())
			}
			if test.wantValues && state.CredentialValues.IsNull() {
				t.Fatal("owned credential values were lost")
			}
			if test.wantModel && !state.CredentialValues.IsNull() {
				t.Fatal("model-created masked values entered state")
			}
		})
	}
}

func TestCredentialPatchMergeOwnershipAndEmptyObjects(t *testing.T) {
	t.Parallel()
	state := credentialTestModel(t, "patch", map[string]interface{}{
		"env":    "prod",
		"nested": map[string]interface{}{"keep": "old", "remove": "owned"},
	}, map[string]interface{}{
		"api_key":  "sk-secret",
		"settings": map[string]interface{}{"keep": "old", "remove": "owned"},
	})
	plan := credentialTestModel(t, "patch", map[string]interface{}{
		"env":    "stage",
		"nested": map[string]interface{}{"keep": "new"},
	}, map[string]interface{}{
		"api_key":  "sk-secret",
		"settings": map[string]interface{}{"keep": "new"},
		"api_base": "https://new.example",
	})
	remote := credentialRemote{
		name: "patch",
		info: map[string]interface{}{
			"env":       "prod",
			"nested":    map[string]interface{}{"keep": "old", "remove": "owned", "external": "preserve"},
			"api_added": "do-not-own",
		},
		values: map[string]interface{}{
			"api_key":   "sk****et",
			"settings":  map[string]interface{}{"keep": "old", "remove": "owned", "external": "preserve"},
			"api_token": "to****en",
		},
	}
	request, err := buildCredentialPatchRequest(state, plan, remote)
	if err != nil {
		t.Fatalf("build patch: %v", err)
	}
	info := request["credential_info"].(map[string]interface{})
	if _, exists := info["api_added"]; exists {
		t.Fatalf("API-added top-level info was absorbed: %#v", info)
	}
	nestedInfo := info["nested"].(map[string]interface{})
	if nestedInfo["keep"] != "new" || nestedInfo["external"] != "preserve" {
		t.Fatalf("nested info patch = %#v", nestedInfo)
	}
	if _, exists := nestedInfo["remove"]; exists {
		t.Fatalf("removed nested info key remained: %#v", nestedInfo)
	}
	values := request["credential_values"].(map[string]interface{})
	if values["api_key"] != "sk-secret" || values["api_base"] != "https://new.example" {
		t.Fatalf("credential values patch = %#v", values)
	}
	if _, exists := values["api_token"]; exists {
		t.Fatalf("API-added top-level values were absorbed: %#v", values)
	}
	nestedValues := values["settings"].(map[string]interface{})
	if nestedValues["external"] != "preserve" {
		t.Fatalf("nested unowned value was not preserved: %#v", nestedValues)
	}
	if _, exists := nestedValues["remove"]; exists {
		t.Fatalf("removed nested value remained: %#v", nestedValues)
	}

	empty := credentialTestModel(t, "empty", map[string]interface{}{}, map[string]interface{}{})
	emptyRequest, err := buildCredentialPatchRequest(empty, empty, credentialRemote{
		name: "empty", info: map[string]interface{}{}, values: map[string]interface{}{},
	})
	if err != nil {
		t.Fatalf("build empty patch: %v", err)
	}
	if got := emptyRequest["credential_info"].(map[string]interface{}); len(got) != 0 {
		t.Fatalf("empty credential_info omitted/changed: %#v", emptyRequest)
	}
	if got := emptyRequest["credential_values"].(map[string]interface{}); len(got) != 0 {
		t.Fatalf("empty credential_values omitted/changed: %#v", emptyRequest)
	}
}

func TestCredentialReadSelectiveOwnershipMaskedLeavesAndDrift(t *testing.T) {
	t.Parallel()
	priorValues := credentialTestDynamic(t, map[string]interface{}{
		"api_key":  "sk-secret",
		"api_base": "https://old.example",
		"credentials": map[string]interface{}{
			"client_secret": "nested-secret",
			"region":        "old-region",
		},
	})
	remote := map[string]interface{}{
		"api_key":  "sk****et",
		"api_base": "https://new.example",
		"credentials": map[string]interface{}{
			"client_secret": "ne****et",
			"region":        "new-region",
			"api_token":     "to****en",
		},
		"outside": "not-owned",
	}
	got, err := reconcileCredentialMap(remote, priorValues, true)
	if err != nil {
		t.Fatalf("reconcile masked values: %v", err)
	}
	object, err := credentialDynamicToJSON(got)
	if err != nil {
		t.Fatalf("decode reconciled values: %v", err)
	}
	if object["api_key"] != "sk-secret" || object["api_base"] != "https://new.example" {
		t.Fatalf("reconciled values = %#v", object)
	}
	if _, exists := object["outside"]; exists {
		t.Fatalf("API-added top-level key entered state: %#v", object)
	}
	nested := object["credentials"].(map[string]interface{})
	if nested["client_secret"] != "nested-secret" || nested["region"] != "new-region" {
		t.Fatalf("reconciled nested values = %#v", nested)
	}
	if _, exists := nested["api_token"]; exists {
		t.Fatalf("API-added nested key entered state: %#v", nested)
	}

	if _, err := reconcileCredentialMap(map[string]interface{}{"api_key": "ot****er"}, credentialTestDynamic(t, map[string]interface{}{"api_key": "sk-secret"}), true); err == nil {
		t.Fatal("non-corresponding mask was accepted")
	}
	if _, err := reconcileCredentialMap(map[string]interface{}{"api_key": "sk****et"}, types.DynamicUnknown(), true); err == nil {
		t.Fatal("unsafe imported secret ownership was reconstructed from a mask")
	}
}

func TestCredentialReadPreservesPriorConcreteDynamicTypesWithoutDrift(t *testing.T) {
	t.Parallel()
	labels := types.ListValueMust(types.StringType, []attr.Value{types.StringValue("prod")})
	priorObject := types.ObjectValueMust(
		map[string]attr.Type{"env": types.StringType, "labels": types.ListType{ElemType: types.StringType}},
		map[string]attr.Value{"env": types.StringValue("prod"), "labels": labels},
	)
	prior := types.DynamicValue(priorObject)
	got, err := reconcileCredentialMap(map[string]interface{}{
		"env": "prod", "labels": []interface{}{"prod"},
	}, prior, false)
	if err != nil {
		t.Fatalf("reconcile no-drift concrete types: %v", err)
	}
	if !got.Equal(prior) {
		t.Fatalf("no-drift dynamic type changed: prior=%#v got=%#v", prior, got)
	}
	withDrift, err := reconcileCredentialMap(map[string]interface{}{
		"env": "stage", "labels": []interface{}{"prod"},
	}, prior, false)
	if err != nil {
		t.Fatalf("reconcile partial drift concrete types: %v", err)
	}
	withDriftObject, ok := withDrift.UnderlyingValue().(types.Object)
	if !ok {
		t.Fatalf("partial drift root type = %T, want object", withDrift.UnderlyingValue())
	}
	if _, ok := withDriftObject.Attributes()["labels"].(types.List); !ok {
		t.Fatalf("unchanged list type was not preserved: %#v", withDriftObject.Attributes()["labels"])
	}
	if withDriftObject.Attributes()["env"].(types.String).ValueString() != "stage" {
		t.Fatalf("unmasked drift was not surfaced: %#v", withDriftObject)
	}

	legacyMap := types.DynamicValue(stringMapValue(map[string]string{"env": "prod"}))
	legacyGot, err := reconcileCredentialMap(map[string]interface{}{"env": "prod"}, legacyMap, false)
	if err != nil || !legacyGot.Equal(legacyMap) {
		t.Fatalf("legacy map(string) state changed on refresh: got=%#v err=%v", legacyGot, err)
	}
}

func TestCredentialUpdateRejectsMaskedUnownedNestedValueBeforePatch(t *testing.T) {
	t.Parallel()
	state := credentialTestModel(t, "safe", map[string]interface{}{}, map[string]interface{}{
		"credentials": map[string]interface{}{"region": "old"},
	})
	plan := credentialTestModel(t, "safe", map[string]interface{}{}, map[string]interface{}{
		"credentials": map[string]interface{}{"region": "new"},
	})
	remote := credentialRemote{
		name: "safe", info: map[string]interface{}{},
		values: map[string]interface{}{
			"credentials": map[string]interface{}{"region": "old", "api_key": "ab****yz"},
		},
	}
	if _, err := buildCredentialPatchRequest(state, plan, remote); err == nil {
		t.Fatal("masked API-added nested value should make update fail before mutation")
	}
}

func TestCredentialPathsEscapeEveryIdentityForm(t *testing.T) {
	t.Parallel()
	names := []string{"slash/name", "percent%name", "space name", "unicodé/雪", "what?", "hash#", "../admin", ".", ".."}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			for label, route := range map[string]string{
				"read":   credentialByNamePath(name),
				"mutate": credentialMutationPath(name),
				"model":  credentialByModelPath(name),
			} {
				if strings.Contains(route, "?") || strings.Contains(route, "#") || strings.Contains(route, "/../") {
					t.Fatalf("%s route is not safely escaped: %q", label, route)
				}
				lastSlash := strings.LastIndex(route, "/")
				decoded, err := url.PathUnescape(route[lastSlash+1:])
				if err != nil || decoded != name {
					t.Fatalf("%s route %q decoded as %q (%v), want %q", label, route, decoded, err, name)
				}
			}
		})
	}
}

func TestCredentialLifecycleSendsEscapedNamesAndUsesExactModelRoute(t *testing.T) {
	t.Parallel()
	credentialName := "../team/cred %?#雪"
	modelID := "models/provider one%?#雪"
	var requests []string
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests = append(requests, request.Method+" "+request.RequestURI)
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(fmt.Sprintf(`{"credential_name":%q,"credential_info":{},"credential_values":{}}`, credentialName)))
	}))
	defer server.Close()
	client := &Client{APIBase: server.URL, APIKey: "admin", HTTPClient: server.Client()}
	credential := &CredentialResource{client: client}
	model := credentialTestModel(t, credentialName, map[string]interface{}{}, map[string]interface{}{})
	if err := credential.readCredential(context.Background(), &model); err != nil {
		t.Fatalf("read escaped credential: %v", err)
	}
	if err := client.DoRequestWithResponse(context.Background(), http.MethodPatch, credentialMutationPath(credentialName), map[string]interface{}{}, nil); err != nil {
		t.Fatalf("patch escaped credential: %v", err)
	}
	if err := client.DoRequestWithResponse(context.Background(), http.MethodDelete, credentialMutationPath(credentialName), nil, nil); err != nil {
		t.Fatalf("delete escaped credential: %v", err)
	}

	var dataSourceSchemaResponse datasource.SchemaResponse
	(&CredentialDataSource{}).Schema(context.Background(), datasource.SchemaRequest{}, &dataSourceSchemaResponse)
	configModel := CredentialDataSourceModel{
		CredentialName: types.StringValue("stable-name"),
		ModelID:        types.StringValue(modelID),
		ID:             types.StringNull(),
		CredentialInfo: types.DynamicUnknown(),
	}
	configState := tfsdk.State{Raw: tftypes.NewValue(dataSourceSchemaResponse.Schema.Type().TerraformType(context.Background()), nil), Schema: dataSourceSchemaResponse.Schema}
	if diagnostics := configState.Set(context.Background(), &configModel); diagnostics.HasError() {
		t.Fatalf("set data source config: %v", diagnostics)
	}
	config := tfsdk.Config{Raw: configState.Raw, Schema: dataSourceSchemaResponse.Schema}
	state := tfsdk.State{Raw: tftypes.NewValue(dataSourceSchemaResponse.Schema.Type().TerraformType(context.Background()), nil), Schema: dataSourceSchemaResponse.Schema}
	response := &datasource.ReadResponse{State: state}
	(&CredentialDataSource{client: client}).Read(context.Background(), datasource.ReadRequest{Config: config}, response)
	if response.Diagnostics.HasError() {
		t.Fatalf("data source diagnostics: %v", response.Diagnostics)
	}

	want := []string{
		http.MethodGet + " " + credentialByNamePath(credentialName),
		http.MethodPatch + " " + credentialMutationPath(credentialName),
		http.MethodDelete + " " + credentialMutationPath(credentialName),
		http.MethodGet + " " + credentialByModelPath(modelID),
	}
	if !reflect.DeepEqual(requests, want) {
		t.Fatalf("requests = %#v, want %#v", requests, want)
	}
	var dataState CredentialDataSourceModel
	if diagnostics := response.State.Get(context.Background(), &dataState); diagnostics.HasError() {
		t.Fatalf("decode data state: %v", diagnostics)
	}
	if dataState.ID.ValueString() != "stable-name" || dataState.CredentialName.ValueString() != "stable-name" {
		t.Fatalf("by-model lookup changed stable identity: %#v", dataState)
	}
}

func TestCredentialImportIsMetadataOnlyAndUnsafeOwnershipDoesNotMutate(t *testing.T) {
	t.Parallel()
	schema := credentialTestSchema(t)
	state := credentialTestState(t, schema, CredentialResourceModel{
		ID:               types.StringNull(),
		CredentialName:   types.StringNull(),
		ModelID:          types.StringNull(),
		CredentialInfo:   types.DynamicNull(),
		CredentialValues: types.DynamicNull(),
	})
	response := &resource.ImportStateResponse{State: state}
	(&CredentialResource{}).ImportState(context.Background(), resource.ImportStateRequest{ID: "import/雪%?#"}, response)
	if response.Diagnostics.HasError() {
		t.Fatalf("import diagnostics: %v", response.Diagnostics)
	}
	var imported CredentialResourceModel
	if diagnostics := response.State.Get(context.Background(), &imported); diagnostics.HasError() {
		t.Fatalf("decode imported state: %v", diagnostics)
	}
	if imported.ID.ValueString() != "import/雪%?#" || !imported.ModelID.IsNull() || !imported.CredentialValues.IsNull() || !imported.CredentialInfo.IsUnknown() {
		t.Fatalf("imported state = %#v", imported)
	}

	secret := "do-not-echo-secret"
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(fmt.Sprintf(`{"credential_name":"unsafe","credential_info":{"kind":"test"},"credential_values":{"api_key":%q}}`, secret)))
	}))
	defer server.Close()
	credential := &CredentialResource{client: &Client{APIBase: server.URL, APIKey: "admin", HTTPClient: server.Client()}}
	unsafe := credentialTestModel(t, "unsafe", map[string]interface{}{"before": "unchanged"}, nil)
	unsafe.CredentialValues = types.DynamicUnknown()
	beforeInfo := unsafe.CredentialInfo
	err := credential.readCredential(context.Background(), &unsafe)
	if err == nil {
		t.Fatal("unsafe secret ownership import succeeded")
	}
	if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "unsafe") {
		t.Fatalf("unsafe import diagnostic echoed identity/body data: %v", err)
	}
	if !unsafe.CredentialValues.IsUnknown() || !unsafe.CredentialInfo.Equal(beforeInfo) {
		t.Fatalf("unsafe read partially mutated state: %#v", unsafe)
	}
}

func TestCredentialMetadataOnlyImportReadHasNoDriftOrMaskState(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"credential_name":"imported","credential_info":{"enabled":true,"retries":3},"credential_values":{"api_key":"sk****et"}}`))
	}))
	defer server.Close()
	credential := &CredentialResource{client: &Client{APIBase: server.URL, APIKey: "admin", HTTPClient: server.Client()}}
	data := credentialTestModel(t, "imported", nil, nil)
	data.CredentialInfo = types.DynamicUnknown()
	if err := credential.readCredential(context.Background(), &data); err != nil {
		t.Fatalf("metadata-only import read: %v", err)
	}
	if !data.CredentialValues.IsNull() {
		t.Fatalf("masked values entered metadata-only state: %#v", data.CredentialValues)
	}
	info, err := credentialDynamicToJSON(data.CredentialInfo)
	if err != nil || info["enabled"] != true || fmt.Sprint(info["retries"]) != "3" {
		t.Fatalf("imported metadata = %#v (%v)", info, err)
	}
	again := data
	if err := credential.readCredential(context.Background(), &again); err != nil {
		t.Fatalf("second metadata read: %v", err)
	}
	if !again.CredentialInfo.Equal(data.CredentialInfo) || !again.CredentialValues.Equal(data.CredentialValues) {
		t.Fatalf("metadata-only refresh drifted: before=%#v after=%#v", data, again)
	}
}

func TestCredentialReadExact404MalformedAndTransientHandling(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		status      int
		body        string
		wantRemoved bool
	}{
		{"exact 404", http.StatusNotFound, `{"error":"missing"}`, true},
		{"transient 500 mentioning 404", http.StatusInternalServerError, `{"error":"upstream 404 unavailable"}`, false},
		{"malformed success", http.StatusOK, `{}`, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				writer.Header().Set("Content-Type", "application/json")
				writer.WriteHeader(test.status)
				_, _ = writer.Write([]byte(test.body))
			}))
			defer server.Close()
			schema := credentialTestSchema(t)
			state := credentialTestState(t, schema, credentialTestModel(t, "read", map[string]interface{}{}, map[string]interface{}{}))
			response := &resource.ReadResponse{State: state}
			(&CredentialResource{client: &Client{APIBase: server.URL, APIKey: "admin", HTTPClient: server.Client()}}).Read(
				context.Background(), resource.ReadRequest{State: state}, response,
			)
			if response.State.Raw.IsNull() != test.wantRemoved {
				t.Fatalf("state removed = %t, want %t; diagnostics=%v", response.State.Raw.IsNull(), test.wantRemoved, response.Diagnostics)
			}
			if !test.wantRemoved && !response.Diagnostics.HasError() {
				t.Fatal("non-404 response should retain state with an error")
			}
			if test.wantRemoved && response.Diagnostics.HasError() {
				t.Fatalf("exact 404 diagnostics: %v", response.Diagnostics)
			}
		})
	}
}

func TestCredentialAcceptedMutationReadFailureRetainsState(t *testing.T) {
	t.Parallel()
	t.Run("create", func(t *testing.T) {
		calls := 0
		server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			calls++
			if request.Method == http.MethodPost {
				writer.WriteHeader(http.StatusOK)
				return
			}
			http.Error(writer, "temporary", http.StatusInternalServerError)
		}))
		defer server.Close()
		schema := credentialTestSchema(t)
		model := credentialTestModel(t, "partial-create", map[string]interface{}{}, map[string]interface{}{"api_key": "secret"})
		model.ID = types.StringUnknown()
		plan := credentialTestPlan(t, schema, model)
		response := &resource.CreateResponse{State: tfsdk.State{Raw: plan.Raw, Schema: schema}}
		(&CredentialResource{client: &Client{APIBase: server.URL, APIKey: "admin", HTTPClient: server.Client()}}).Create(
			context.Background(), resource.CreateRequest{Plan: plan}, response,
		)
		if response.Diagnostics.HasError() || calls != 2 {
			t.Fatalf("accepted create response: calls=%d diagnostics=%v", calls, response.Diagnostics)
		}
		var state CredentialResourceModel
		if diagnostics := response.State.Get(context.Background(), &state); diagnostics.HasError() {
			t.Fatalf("decode partial create state: %v", diagnostics)
		}
		if state.ID.ValueString() != "partial-create" || state.CredentialValues.IsNull() {
			t.Fatalf("partial create lost recovery state: %#v", state)
		}
	})

	t.Run("update", func(t *testing.T) {
		calls := 0
		server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			calls++
			writer.Header().Set("Content-Type", "application/json")
			switch calls {
			case 1:
				_, _ = writer.Write([]byte(`{"credential_name":"partial-update","credential_info":{"env":"old"},"credential_values":{"api_key":"se****et"}}`))
			case 2:
				_, _ = writer.Write([]byte(`{"success":true}`))
			default:
				_, _ = writer.Write([]byte(`{}`))
			}
		}))
		defer server.Close()
		schema := credentialTestSchema(t)
		stateModel := credentialTestModel(t, "partial-update", map[string]interface{}{"env": "old"}, map[string]interface{}{"api_key": "secret"})
		planModel := credentialTestModel(t, "partial-update", map[string]interface{}{"env": "new"}, map[string]interface{}{"api_key": "secret"})
		state := credentialTestState(t, schema, stateModel)
		plan := credentialTestPlan(t, schema, planModel)
		response := &resource.UpdateResponse{State: state}
		(&CredentialResource{client: &Client{APIBase: server.URL, APIKey: "admin", HTTPClient: server.Client()}}).Update(
			context.Background(), resource.UpdateRequest{State: state, Plan: plan}, response,
		)
		if response.Diagnostics.HasError() || calls != 3 {
			t.Fatalf("accepted update response: calls=%d diagnostics=%v", calls, response.Diagnostics)
		}
		var updated CredentialResourceModel
		if diagnostics := response.State.Get(context.Background(), &updated); diagnostics.HasError() {
			t.Fatalf("decode partial update state: %v", diagnostics)
		}
		info, _ := credentialDynamicToJSON(updated.CredentialInfo)
		if info["env"] != "new" || updated.ID.ValueString() != "partial-update" {
			t.Fatalf("partial update lost planned state: %#v", updated)
		}
	})
}

func TestCredentialDiagnosticsDoNotEchoPathOrResponseBody(t *testing.T) {
	t.Parallel()
	credentialName := "secret/name?token#value"
	bodySecret := "body-secret-value"
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		writer.WriteHeader(http.StatusInternalServerError)
		_, _ = writer.Write([]byte(fmt.Sprintf(`{"error":%q,"url":%q}`, bodySecret, request.RequestURI)))
	}))
	defer server.Close()
	schema := credentialTestSchema(t)
	state := credentialTestState(t, schema, credentialTestModel(t, credentialName, map[string]interface{}{}, map[string]interface{}{"api_key": "request-secret"}))
	response := &resource.ReadResponse{State: state}
	(&CredentialResource{client: &Client{APIBase: server.URL, APIKey: "admin", HTTPClient: server.Client()}}).Read(
		context.Background(), resource.ReadRequest{State: state}, response,
	)
	if !response.Diagnostics.HasError() {
		t.Fatal("expected read diagnostic")
	}
	var diagnosticText strings.Builder
	for _, diagnostic := range response.Diagnostics {
		diagnosticText.WriteString(diagnostic.Summary())
		diagnosticText.WriteString(diagnostic.Detail())
	}
	text := diagnosticText.String()
	for _, forbidden := range []string{credentialName, bodySecret, "request-secret", credentialByNamePath(credentialName)} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("credential diagnostic leaked %q: %s", forbidden, text)
		}
	}
}

func TestCredentialDestroyExact404AndFailure(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name      string
		status    int
		wantError bool
	}{{"success", http.StatusOK, false}, {"not found", http.StatusNotFound, false}, {"transient", http.StatusBadGateway, true}} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				writer.WriteHeader(test.status)
			}))
			defer server.Close()
			schema := credentialTestSchema(t)
			state := credentialTestState(t, schema, credentialTestModel(t, "destroy/../%?#", map[string]interface{}{}, map[string]interface{}{}))
			response := &resource.DeleteResponse{}
			(&CredentialResource{client: &Client{APIBase: server.URL, APIKey: "admin", HTTPClient: server.Client()}}).Delete(
				context.Background(), resource.DeleteRequest{State: state}, response,
			)
			if response.Diagnostics.HasError() != test.wantError {
				t.Fatalf("delete diagnostics = %v, want error %t", response.Diagnostics, test.wantError)
			}
		})
	}
}

func TestCredentialV0StateUpgradePreservesIdentityAlternativesAndMaps(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"id":"legacy","credential_name":"legacy","model_id":"model-1","credential_info":{"env":"prod"},"credential_values":{"api_key":"real-secret"}}`)
	upgrader := (&CredentialResource{}).UpgradeState(context.Background())[0]
	response := &resource.UpgradeStateResponse{}
	upgrader.StateUpgrader(context.Background(), resource.UpgradeStateRequest{RawState: &tfprotov6.RawState{JSON: raw}}, response)
	if response.Diagnostics.HasError() || response.DynamicValue == nil {
		t.Fatalf("upgrade diagnostics=%v value=%#v", response.Diagnostics, response.DynamicValue)
	}
	var got map[string]interface{}
	if err := json.Unmarshal(response.DynamicValue.JSON, &got); err != nil {
		t.Fatalf("decode upgraded state: %v", err)
	}
	if got["id"] != "legacy" || got["model_id"] != "model-1" {
		t.Fatalf("upgrade changed identity/model: %#v", got)
	}
	values := got["credential_values"].(map[string]interface{})
	if values["api_key"] != "real-secret" {
		t.Fatalf("upgrade changed owned secret: %#v", got)
	}
}

func TestCredentialImportWritesExpectedAttributes(t *testing.T) {
	// Keep a path-level assertion separate from the lifecycle test so provider
	// smoke coverage can safely skip network reads during ImportState.
	t.Parallel()
	schema := credentialTestSchema(t)
	state := credentialTestState(t, schema, CredentialResourceModel{
		ID: types.StringNull(), CredentialName: types.StringNull(), ModelID: types.StringNull(),
		CredentialInfo: types.DynamicNull(), CredentialValues: types.DynamicNull(),
	})
	response := &resource.ImportStateResponse{State: state}
	(&CredentialResource{}).ImportState(context.Background(), resource.ImportStateRequest{ID: "name"}, response)
	if response.Diagnostics.HasError() {
		t.Fatalf("import diagnostics: %v", response.Diagnostics)
	}
	var id string
	if diagnostics := response.State.GetAttribute(context.Background(), path.Root("id"), &id); diagnostics.HasError() || id != "name" {
		t.Fatalf("import ID = %q diagnostics=%v", id, diagnostics)
	}
}
