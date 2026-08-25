package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

func organizationProtocolJSON(id string, rpm, tpm string, config bool) string {
	idValue := "null"
	organizationID := "null"
	models := "null"
	metadata := "null"
	blocked := "null"
	tags := "null"
	if !config {
		idValue = fmt.Sprintf("%q", id)
		organizationID = fmt.Sprintf("%q", id)
		models = "[]"
		metadata = "{}"
		blocked = "false"
		tags = "[]"
	}
	return fmt.Sprintf(`{"id":%s,"organization_id":%s,"organization_alias":"acme","models":%s,"budget_id":null,"max_budget":null,"tpm_limit":null,"rpm_limit":null,"model_rpm_limit":%s,"model_tpm_limit":%s,"budget_duration":null,"metadata":%s,"blocked":%s,"tags":%s,"created_at":null}`,
		idValue, organizationID, models, rpm, tpm, metadata, blocked, tags)
}

func organizationProtocolDynamic(t *testing.T, schema *tfprotov6.Schema, raw string) *tfprotov6.DynamicValue {
	t.Helper()
	value, err := tftypes.ValueFromJSON([]byte(raw), schema.ValueType())
	if err != nil {
		t.Fatalf("build organization protocol value: %v", err)
	}
	return accessGroupProtocolDynamicValue(t, schema, value)
}

func TestOrganizationNumericMapRemovalFrameworkPlans(t *testing.T) {
	ctx := context.Background()
	protocolServer := providerserver.NewProtocol6(New("test")())()
	schemas, err := protocolServer.GetProviderSchema(ctx, &tfprotov6.GetProviderSchemaRequest{})
	if err != nil || accessGroupProtocolDiagnosticsHaveError(schemas.Diagnostics) {
		t.Fatalf("get schemas: %v, %v", err, schemas.Diagnostics)
	}
	schema := schemas.ResourceSchemas["litellm_organization"]
	fullRPM := `{"a":1,"b":2}`
	fullTPM := `{"a":10,"b":20}`
	state := organizationProtocolDynamic(t, schema, organizationProtocolJSON("org-1", fullRPM, fullTPM, false))
	config := organizationProtocolDynamic(t, schema, organizationProtocolJSON("org-1", fullRPM, fullTPM, true))

	seed, err := protocolServer.PlanResourceChange(ctx, &tfprotov6.PlanResourceChangeRequest{
		TypeName: "litellm_organization", Config: config, PriorState: state, ProposedNewState: state,
	})
	if err != nil || accessGroupProtocolDiagnosticsHaveError(seed.Diagnostics) {
		t.Fatalf("seed ownership plan: %v, %v", err, seed.Diagnostics)
	}
	if len(seed.RequiresReplace) != 0 {
		t.Fatalf("unchanged configured maps required replacement: %v", seed.RequiresReplace)
	}
	if len(seed.PlannedPrivate) == 0 {
		t.Fatal("configured map ownership was not recorded privately")
	}

	tests := []struct {
		name        string
		rpm         string
		wantReplace bool
	}{
		{name: "value change", rpm: `{"a":3,"b":2}`},
		{name: "addition", rpm: `{"a":1,"b":2,"c":3}`},
		{name: "owned key removal", rpm: `{"a":1}`, wantReplace: true},
		{name: "owned nonempty to empty", rpm: `{}`, wantReplace: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			planned := organizationProtocolDynamic(t, schema, organizationProtocolJSON("org-1", test.rpm, fullTPM, false))
			configured := organizationProtocolDynamic(t, schema, organizationProtocolJSON("org-1", test.rpm, fullTPM, true))
			response, err := protocolServer.PlanResourceChange(ctx, &tfprotov6.PlanResourceChangeRequest{
				TypeName: "litellm_organization", Config: configured, PriorState: state, ProposedNewState: planned, PriorPrivate: seed.PlannedPrivate,
			})
			if err != nil || accessGroupProtocolDiagnosticsHaveError(response.Diagnostics) {
				t.Fatalf("plan: %v, %v", err, response.Diagnostics)
			}
			if got := len(response.RequiresReplace) > 0; got != test.wantReplace {
				t.Fatalf("requires replacement = %t, want %t (%v)", got, test.wantReplace, response.RequiresReplace)
			}
		})
	}

	// An import/upgrade has visible values but no ownership marker. A removal or
	// {} must not replace or claim a clear; the plan retains API-visible keys.
	for _, rpm := range []string{`{"a":1}`, `{}`, `null`} {
		configured := organizationProtocolDynamic(t, schema, organizationProtocolJSON("org-1", rpm, fullTPM, true))
		planned := organizationProtocolDynamic(t, schema, organizationProtocolJSON("org-1", rpm, fullTPM, false))
		response, err := protocolServer.PlanResourceChange(ctx, &tfprotov6.PlanResourceChangeRequest{
			TypeName: "litellm_organization", Config: configured, PriorState: state, ProposedNewState: planned,
		})
		if err != nil || accessGroupProtocolDiagnosticsHaveError(response.Diagnostics) {
			t.Fatalf("unowned compatibility plan for %s: %v, %v", rpm, err, response.Diagnostics)
		}
		if len(response.RequiresReplace) != 0 {
			t.Fatalf("unowned compatibility plan for %s required replacement", rpm)
		}
		attributes := protocolAttributeMap(t, schema, response.PlannedState)
		plannedRPM := protocolInt64Map(t, attributes["model_rpm_limit"])
		if plannedRPM["a"] != 1 || plannedRPM["b"] != 2 {
			t.Fatalf("unowned plan falsely cleared visible keys: %#v", plannedRPM)
		}
	}
}

func TestOrganizationNumericMapMergeMutationAndRead(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	var mutex sync.Mutex
	rpm := map[string]int64{"a": 1, "b": 2}
	tpm := map[string]int64{"a": 10}
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		mutex.Lock()
		defer mutex.Unlock()
		switch request.URL.Path {
		case "/organization/update":
			body, err := io.ReadAll(request.Body)
			if err != nil {
				t.Fatalf("read update: %v", err)
			}
			var payload map[string]interface{}
			if err := decodeJSONUseNumber(body, &payload); err != nil {
				t.Fatalf("decode update: %v", err)
			}
			if values, ok := payload["model_rpm_limit"].(map[string]interface{}); ok {
				for key, value := range values {
					number, err := exactInt64FromAPI(value)
					if err != nil {
						t.Fatalf("decode RPM value: %v", err)
					}
					rpm[key] = number
				}
			}
			_, _ = writer.Write([]byte(`{}`))
		case "/organization/info":
			_ = json.NewEncoder(writer).Encode(map[string]interface{}{
				"organization_info": map[string]interface{}{
					"organization_id": "org-1", "organization_alias": "acme",
					"metadata": map[string]interface{}{"model_rpm_limit": rpm, "model_tpm_limit": tpm},
				},
			})
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()

	client := &Client{APIBase: server.URL, APIKey: "test-key", HTTPClient: server.Client()}
	request, err := (&OrganizationResource{}).buildOrganizationRequest(ctx, &OrganizationResourceModel{
		OrganizationID:    types.StringValue("org-1"),
		OrganizationAlias: types.StringValue("acme"),
		ModelRPMLimit: types.MapValueMust(types.Int64Type, map[string]attr.Value{
			"a": types.Int64Value(3), "c": types.Int64Value(4),
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := client.DoRequestWithResponse(ctx, http.MethodPatch, "/organization/update", request, nil); err != nil {
		t.Fatal(err)
	}

	state := &OrganizationResourceModel{
		OrganizationID: types.StringValue("org-1"),
		ModelRPMLimit: types.MapValueMust(types.Int64Type, map[string]attr.Value{
			"a": types.Int64Value(1), "b": types.Int64Value(2), "c": types.Int64Value(4),
		}),
		ModelTPMLimit: types.MapValueMust(types.Int64Type, map[string]attr.Value{"a": types.Int64Value(10)}),
	}
	if err := (&OrganizationResource{client: client}).readOrganization(ctx, state); err != nil {
		t.Fatal(err)
	}
	values := map[string]int64{}
	if diagnostics := state.ModelRPMLimit.ElementsAs(ctx, &values, false); diagnostics.HasError() {
		t.Fatalf("decode RPM state: %v", diagnostics)
	}
	if values["a"] != 3 || values["b"] != 2 || values["c"] != 4 {
		t.Fatalf("merge mutation/read lost keys: %#v", values)
	}
}
