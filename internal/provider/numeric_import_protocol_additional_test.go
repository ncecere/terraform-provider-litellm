package provider

import (
	"context"
	"math/big"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

func protocolNestedAttribute(t *testing.T, value tftypes.Value, name string) tftypes.Value {
	t.Helper()
	attributes := map[string]tftypes.Value{}
	if err := value.As(&attributes); err != nil {
		t.Fatalf("decode nested protocol object: %v", err)
	}
	child, ok := attributes[name]
	if !ok {
		t.Fatalf("nested protocol object omitted %q (value type %s, attributes %#v)", name, value.Type().String(), attributes)
	}
	return child
}

func TestAdditionalNumericImportProtocolsAdoptOnceAndTransitionMarker(t *testing.T) {
	ctx := context.Background()
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		switch request.URL.Path {
		case "/v1/agents/agent-import":
			_, _ = writer.Write([]byte(`{"agent_id":"agent-import","agent_name":"imported agent","tpm_limit":9007199254740993,"rpm_limit":10,"session_tpm_limit":11,"session_rpm_limit":12}`))
		case "/budget/info":
			_, _ = writer.Write([]byte(`[{"budget_id":"budget-import","max_budget":12.5,"soft_budget":10,"max_parallel_requests":2,"tpm_limit":9007199254740993,"rpm_limit":20}]`))
		case "/search_tools/search-import":
			_, _ = writer.Write([]byte(`{"search_tool_id":"search-import","search_tool_name":"imported search","litellm_params":{"search_provider":"tavily","timeout":3.5,"max_retries":9007199254740993}}`))
		case "/v1/mcp/server/mcp-import":
			_, _ = writer.Write([]byte(`{"server_id":"mcp-import","server_name":"imported mcp","url":"https://mcp.example.test","transport":"http","mcp_info":{"mcp_server_cost_info":{"default_cost_per_query":0.125,"tool_name_to_cost_per_query":{"search":0.25}}}}`))
		case "/organization/info":
			_, _ = writer.Write([]byte(`{"organization_id":"org-import","members":[{"user_id":"user-import","organization_id":"org-import","user_role":"internal_user","budget_id":"member-budget","litellm_budget_table":{"budget_id":"member-budget","max_budget":42.5}}]}`))
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()

	protocolServer := providerserver.NewProtocol6(New("test")())()
	schemaResponse, err := protocolServer.GetProviderSchema(ctx, &tfprotov6.GetProviderSchemaRequest{})
	if err != nil || accessGroupProtocolDiagnosticsHaveError(schemaResponse.Diagnostics) {
		t.Fatalf("get provider schema: %v, %v", err, schemaResponse.Diagnostics)
	}
	providerValue, err := tftypes.ValueFromJSON(
		[]byte(`{"api_base":"`+server.URL+`","api_key":"test-key","insecure_skip_verify":null,"litellm_changed_by":null}`),
		schemaResponse.Provider.ValueType(),
	)
	if err != nil {
		t.Fatalf("build provider config: %v", err)
	}
	configureResponse, err := protocolServer.ConfigureProvider(ctx, &tfprotov6.ConfigureProviderRequest{
		Config: accessGroupProtocolDynamicValue(t, schemaResponse.Provider, providerValue),
	})
	if err != nil || accessGroupProtocolDiagnosticsHaveError(configureResponse.Diagnostics) {
		t.Fatalf("configure provider: %v, %v", err, configureResponse.Diagnostics)
	}

	tests := []struct {
		name       string
		typeName   string
		importID   string
		assertRead func(*testing.T, map[string]tftypes.Value)
	}{
		{
			name: "agent", typeName: "litellm_agent", importID: "agent-import",
			assertRead: func(t *testing.T, attributes map[string]tftypes.Value) {
				if got := protocolInt64(t, attributes["tpm_limit"]); got != 9007199254740993 {
					t.Fatalf("imported agent tpm_limit = %d", got)
				}
			},
		},
		{
			name: "budget", typeName: "litellm_budget", importID: "budget-import",
			assertRead: func(t *testing.T, attributes map[string]tftypes.Value) {
				if got := protocolInt64(t, attributes["tpm_limit"]); got != 9007199254740993 {
					t.Fatalf("imported budget tpm_limit = %d", got)
				}
			},
		},
		{
			name: "search tool", typeName: "litellm_search_tool", importID: "search-import",
			assertRead: func(t *testing.T, attributes map[string]tftypes.Value) {
				if got := protocolInt64(t, attributes["max_retries"]); got != 9007199254740993 {
					t.Fatalf("imported search max_retries = %d", got)
				}
			},
		},
		{
			name: "mcp server", typeName: "litellm_mcp_server", importID: "mcp-import",
			assertRead: func(t *testing.T, attributes map[string]tftypes.Value) {
				mcpInfo := protocolNestedAttribute(t, attributes["mcp_info"], "mcp_server_cost_info")
				costs := map[string]tftypes.Value{}
				if err := mcpInfo.As(&costs); err != nil {
					t.Fatalf("decode MCP cost info: %v", err)
				}
				toolCosts := map[string]tftypes.Value{}
				if err := costs["tool_name_to_cost_per_query"].As(&toolCosts); err != nil {
					t.Fatalf("decode MCP tool costs: %v", err)
				}
				var cost big.Float
				if err := toolCosts["search"].As(&cost); err != nil {
					t.Fatalf("decode imported MCP search cost: %v", err)
				}
				value, _ := cost.Float64()
				if value != 0.25 {
					t.Fatalf("imported MCP search cost = %v", value)
				}
			},
		},
		{
			name: "organization member", typeName: "litellm_organization_member", importID: "org-import:user-import",
			assertRead: func(t *testing.T, attributes map[string]tftypes.Value) {
				var budget big.Float
				if err := attributes["max_budget_in_organization"].As(&budget); err != nil {
					t.Fatalf("decode organization member budget: %v", err)
				}
				value, _ := budget.Float64()
				if value != 42.5 {
					t.Fatalf("imported organization member budget = %v", value)
				}
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			schema := schemaResponse.ResourceSchemas[test.typeName]
			importResponse, err := protocolServer.ImportResourceState(ctx, &tfprotov6.ImportResourceStateRequest{TypeName: test.typeName, ID: test.importID})
			if err != nil || accessGroupProtocolDiagnosticsHaveError(importResponse.Diagnostics) || len(importResponse.ImportedResources) != 1 {
				t.Fatalf("import: %v, %v", err, importResponse.Diagnostics)
			}
			imported := importResponse.ImportedResources[0]
			if len(imported.Private) == 0 {
				t.Fatal("numeric import marker was not stored")
			}
			firstRead, err := protocolServer.ReadResource(ctx, &tfprotov6.ReadResourceRequest{
				TypeName: test.typeName, CurrentState: imported.State, Private: imported.Private,
			})
			if err != nil || accessGroupProtocolDiagnosticsHaveError(firstRead.Diagnostics) {
				t.Fatalf("first import read: %v, %v", err, firstRead.Diagnostics)
			}
			test.assertRead(t, protocolAttributeMap(t, schema, firstRead.NewState))
			if len(firstRead.Private) != 0 {
				t.Fatalf("numeric import marker was not cleared after successful first read: %x", firstRead.Private)
			}

			secondRead, err := protocolServer.ReadResource(ctx, &tfprotov6.ReadResourceRequest{
				TypeName: test.typeName, CurrentState: firstRead.NewState, Private: firstRead.Private,
			})
			if err != nil || accessGroupProtocolDiagnosticsHaveError(secondRead.Diagnostics) {
				t.Fatalf("second import read: %v, %v", err, secondRead.Diagnostics)
			}
			firstValue, _ := firstRead.NewState.Unmarshal(schema.ValueType())
			secondValue, _ := secondRead.NewState.Unmarshal(schema.ValueType())
			if !firstValue.Equal(secondValue) {
				t.Fatal("second read drifted after numeric import marker transition")
			}
		})
	}
}
