package provider

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

func protocolPrivateHasKey(t *testing.T, private []byte, key string) bool {
	t.Helper()
	if len(private) == 0 {
		return false
	}
	values := map[string]json.RawMessage{}
	if err := json.Unmarshal(private, &values); err != nil {
		t.Fatalf("decode protocol private state: %v", err)
	}
	_, exists := values[key]
	return exists
}

func TestImportMarkerSurvivesEmptyNullAndWrongIdentityBeforeValidRead(t *testing.T) {
	ctx := context.Background()
	var reads atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		switch reads.Add(1) {
		case 1:
			// A 2xx empty body is not an authoritative resource response.
		case 2:
			_, _ = writer.Write([]byte("null"))
		case 3:
			_, _ = writer.Write([]byte(`{"agent_id":"wrong-agent","agent_name":"wrong","tpm_limit":1}`))
		default:
			_, _ = writer.Write([]byte(`{"agent_id":"agent-import","agent_name":"imported","tpm_limit":9007199254740993}`))
		}
	}))
	defer server.Close()

	protocolServer := providerserver.NewProtocol6(New("test")())()
	schemas, err := protocolServer.GetProviderSchema(ctx, &tfprotov6.GetProviderSchemaRequest{})
	if err != nil || accessGroupProtocolDiagnosticsHaveError(schemas.Diagnostics) {
		t.Fatalf("schema: %v, %v", err, schemas.Diagnostics)
	}
	providerValue, err := tftypes.ValueFromJSON(
		[]byte(`{"api_base":"`+server.URL+`","api_key":"test-key","insecure_skip_verify":null,"litellm_changed_by":null}`),
		schemas.Provider.ValueType(),
	)
	if err != nil {
		t.Fatal(err)
	}
	configured, err := protocolServer.ConfigureProvider(ctx, &tfprotov6.ConfigureProviderRequest{
		Config: accessGroupProtocolDynamicValue(t, schemas.Provider, providerValue),
	})
	if err != nil || accessGroupProtocolDiagnosticsHaveError(configured.Diagnostics) {
		t.Fatalf("configure: %v, %v", err, configured.Diagnostics)
	}
	imported, err := protocolServer.ImportResourceState(ctx, &tfprotov6.ImportResourceStateRequest{
		TypeName: "litellm_agent",
		ID:       "agent-import",
	})
	if err != nil || accessGroupProtocolDiagnosticsHaveError(imported.Diagnostics) || len(imported.ImportedResources) != 1 {
		t.Fatalf("import: %v, %v", err, imported.Diagnostics)
	}

	resourceState := imported.ImportedResources[0]
	currentState := resourceState.State
	private := resourceState.Private
	schema := schemas.ResourceSchemas["litellm_agent"]
	for _, failure := range []string{"empty", "null", "wrong identity"} {
		response, err := protocolServer.ReadResource(ctx, &tfprotov6.ReadResourceRequest{
			TypeName:     "litellm_agent",
			CurrentState: currentState,
			Private:      private,
		})
		if err != nil || !accessGroupProtocolDiagnosticsHaveError(response.Diagnostics) {
			t.Fatalf("%s first-read response was accepted: %v, %v", failure, err, response.Diagnostics)
		}
		if !protocolPrivateHasKey(t, response.Private, numericImportedPrivateKey) {
			t.Fatalf("%s first-read response cleared the import marker", failure)
		}
		before, _ := currentState.Unmarshal(schema.ValueType())
		after, _ := response.NewState.Unmarshal(schema.ValueType())
		if !before.Equal(after) {
			t.Fatalf("%s first-read response changed prior state", failure)
		}
		currentState = response.NewState
		private = response.Private
	}

	valid, err := protocolServer.ReadResource(ctx, &tfprotov6.ReadResourceRequest{
		TypeName:     "litellm_agent",
		CurrentState: currentState,
		Private:      private,
	})
	if err != nil || accessGroupProtocolDiagnosticsHaveError(valid.Diagnostics) {
		t.Fatalf("valid read: %v, %v", err, valid.Diagnostics)
	}
	if protocolPrivateHasKey(t, valid.Private, numericImportedPrivateKey) {
		t.Fatalf("authoritative read retained marker: %x", valid.Private)
	}
	attributes := protocolAttributeMap(t, schema, valid.NewState)
	if got := protocolInt64(t, attributes["tpm_limit"]); got != 9007199254740993 {
		t.Fatalf("exact imported TPM = %d", got)
	}
}
