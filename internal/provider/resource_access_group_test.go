package provider

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	datasourceschema "github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	resourceschema "github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

func accessGroupTestSchema(t *testing.T) resourceschema.Schema {
	t.Helper()
	var response resource.SchemaResponse
	(&AccessGroupResource{}).Schema(context.Background(), resource.SchemaRequest{}, &response)
	if response.Diagnostics.HasError() {
		t.Fatalf("schema diagnostics: %v", response.Diagnostics)
	}
	return response.Schema
}

func accessGroupTestState(t *testing.T, schema resourceschema.Schema, data AccessGroupResourceModel) tfsdk.State {
	t.Helper()
	state := tfsdk.State{Raw: tftypes.NewValue(schema.Type().TerraformType(context.Background()), nil), Schema: schema}
	if diagnostics := state.Set(context.Background(), &data); diagnostics.HasError() {
		t.Fatalf("set test state: %v", diagnostics)
	}
	return state
}

func accessGroupTestPlan(t *testing.T, schema resourceschema.Schema, data AccessGroupResourceModel) tfsdk.Plan {
	t.Helper()
	plan := tfsdk.Plan{Raw: tftypes.NewValue(schema.Type().TerraformType(context.Background()), nil), Schema: schema}
	if diagnostics := plan.Set(context.Background(), &data); diagnostics.HasError() {
		t.Fatalf("set test plan: %v", diagnostics)
	}
	return plan
}

func stringSet(values ...string) types.Set {
	elements := make([]attr.Value, 0, len(values))
	for _, value := range values {
		elements = append(elements, types.StringValue(value))
	}
	return types.SetValueMust(types.StringType, elements)
}

func TestAccessGroupModelNamesSchemaIsRequiredNonEmptySet(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	var response resource.SchemaResponse
	(&AccessGroupResource{}).Schema(ctx, resource.SchemaRequest{}, &response)
	if response.Diagnostics.HasError() {
		t.Fatalf("schema diagnostics: %v", response.Diagnostics)
	}
	if response.Schema.Version != 1 {
		t.Fatalf("schema version = %d, want 1", response.Schema.Version)
	}
	attribute, ok := response.Schema.Attributes["model_names"].(resourceschema.SetAttribute)
	if !ok {
		t.Fatalf("model_names schema type = %T, want schema.SetAttribute", response.Schema.Attributes["model_names"])
	}
	if !attribute.Required || attribute.Optional || attribute.Computed {
		t.Fatalf("model_names must remain required: %#v", attribute)
	}
	if len(attribute.Validators) != 2 {
		t.Fatalf("model_names validators = %d, want size and element validation", len(attribute.Validators))
	}

	for name, test := range map[string]struct {
		value     types.Set
		wantError bool
	}{
		"empty collection": {value: stringSet(), wantError: true},
		"empty reference":  {value: stringSet(""), wantError: true},
		"one reference":    {value: stringSet("gpt-4o")},
		"unknown":          {value: types.SetUnknown(types.StringType)},
	} {
		t.Run(name, func(t *testing.T) {
			var validationResponse validator.SetResponse
			request := validator.SetRequest{Path: path.Root("model_names"), ConfigValue: test.value}
			for _, setValidator := range attribute.Validators {
				setValidator.ValidateSet(ctx, request, &validationResponse)
			}
			if got := validationResponse.Diagnostics.HasError(); got != test.wantError {
				t.Fatalf("validation error = %t, want %t: %v", got, test.wantError, validationResponse.Diagnostics)
			}
		})
	}
}

func TestAccessGroupModelNamesRequestIsSortedAndDeduplicated(t *testing.T) {
	t.Parallel()

	got, err := accessGroupModelNames(context.Background(), stringSet("z-model", "a-model", "z-model"))
	if err != nil {
		t.Fatalf("accessGroupModelNames: %v", err)
	}
	want := []string{"a-model", "z-model"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("model_names = %v, want %v", got, want)
	}
}

func TestAccessGroupLifecycleIsOrderIndependentAndUpdatesInPlace(t *testing.T) {
	t.Parallel()

	remoteModels := []string{"a-model", "z-model"}
	var methods []string
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		methods = append(methods, request.Method+" "+request.URL.Path)
		writer.Header().Set("Content-Type", "application/json")
		switch {
		case request.Method == http.MethodPost && request.URL.Path == "/access_group/new":
			var body struct {
				AccessGroup string   `json:"access_group"`
				ModelNames  []string `json:"model_names"`
			}
			if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
				t.Errorf("decode create body: %v", err)
			}
			if body.AccessGroup != "ordered-group" || !reflect.DeepEqual(body.ModelNames, []string{"a-model", "z-model"}) {
				t.Errorf("create body = %#v", body)
			}
			_, _ = writer.Write([]byte(`{}`))
		case request.Method == http.MethodPut && request.URL.Path == "/access_group/ordered-group/update":
			var body struct {
				ModelNames []string `json:"model_names"`
			}
			if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
				t.Errorf("decode update body: %v", err)
			}
			if !reflect.DeepEqual(body.ModelNames, []string{"a-model", "b-model"}) {
				t.Errorf("update model_names = %v", body.ModelNames)
			}
			remoteModels = []string{"b-model", "a-model"}
			_, _ = writer.Write([]byte(`{}`))
		case request.Method == http.MethodGet && request.URL.Path == "/access_group/ordered-group/info":
			_ = json.NewEncoder(writer).Encode(map[string]interface{}{
				"access_group": "ordered-group",
				"model_names":  remoteModels,
			})
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()

	schema := accessGroupTestSchema(t)
	resourceUnderTest := &AccessGroupResource{client: &Client{APIBase: server.URL, APIKey: "test-key", HTTPClient: server.Client()}}
	createPlan := accessGroupTestPlan(t, schema, AccessGroupResourceModel{
		ID:          types.StringUnknown(),
		AccessGroup: types.StringValue("ordered-group"),
		ModelNames:  stringSet("z-model", "a-model"),
	})
	createResponse := &resource.CreateResponse{State: tfsdk.State{Raw: createPlan.Raw, Schema: schema}}
	resourceUnderTest.Create(context.Background(), resource.CreateRequest{Plan: createPlan}, createResponse)
	if createResponse.Diagnostics.HasError() {
		t.Fatalf("create diagnostics: %v", createResponse.Diagnostics)
	}
	var created AccessGroupResourceModel
	if diagnostics := createResponse.State.Get(context.Background(), &created); diagnostics.HasError() {
		t.Fatalf("decode create state: %v", diagnostics)
	}
	if !created.ModelNames.Equal(stringSet("a-model", "z-model")) {
		t.Fatalf("created model_names = %v", created.ModelNames)
	}

	updatePlan := accessGroupTestPlan(t, schema, AccessGroupResourceModel{
		ID:          created.ID,
		AccessGroup: created.AccessGroup,
		ModelNames:  stringSet("b-model", "a-model"),
	})
	updateResponse := &resource.UpdateResponse{State: tfsdk.State{Raw: updatePlan.Raw, Schema: schema}}
	resourceUnderTest.Update(context.Background(), resource.UpdateRequest{Plan: updatePlan, State: createResponse.State}, updateResponse)
	if updateResponse.Diagnostics.HasError() {
		t.Fatalf("update diagnostics: %v", updateResponse.Diagnostics)
	}
	var updated AccessGroupResourceModel
	if diagnostics := updateResponse.State.Get(context.Background(), &updated); diagnostics.HasError() {
		t.Fatalf("decode update state: %v", diagnostics)
	}
	if updated.ID.ValueString() != "ordered-group" || !updated.ModelNames.Equal(stringSet("a-model", "b-model")) {
		t.Fatalf("updated state = %#v", updated)
	}

	// A subsequent refresh returns the opposite order. Set equality retains the
	// same membership, which is the no-drift condition Terraform evaluates.
	remoteModels = []string{"a-model", "b-model"}
	readResponse := &resource.ReadResponse{State: updateResponse.State}
	resourceUnderTest.Read(context.Background(), resource.ReadRequest{State: updateResponse.State}, readResponse)
	if readResponse.Diagnostics.HasError() {
		t.Fatalf("read diagnostics: %v", readResponse.Diagnostics)
	}
	var refreshed AccessGroupResourceModel
	if diagnostics := readResponse.State.Get(context.Background(), &refreshed); diagnostics.HasError() {
		t.Fatalf("decode refreshed state: %v", diagnostics)
	}
	if !refreshed.ModelNames.Equal(updated.ModelNames) {
		t.Fatalf("refresh introduced order-only drift: before=%v after=%v", updated.ModelNames, refreshed.ModelNames)
	}

	wantMethods := []string{
		"POST /access_group/new",
		"GET /access_group/ordered-group/info",
		"PUT /access_group/ordered-group/update",
		"GET /access_group/ordered-group/info",
		"GET /access_group/ordered-group/info",
	}
	if !reflect.DeepEqual(methods, wantMethods) {
		t.Fatalf("API methods = %v, want %v", methods, wantMethods)
	}
}

func TestAccessGroupImportReadsUnorderedMembership(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodGet || request.URL.Path != "/access_group/imported-group/info" {
			http.NotFound(writer, request)
			return
		}
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"access_group":"imported-group","model_names":["z-model","a-model"]}`))
	}))
	defer server.Close()

	schema := accessGroupTestSchema(t)
	resourceUnderTest := &AccessGroupResource{client: &Client{APIBase: server.URL, APIKey: "test-key", HTTPClient: server.Client()}}
	importState := accessGroupTestState(t, schema, AccessGroupResourceModel{ModelNames: types.SetNull(types.StringType)})
	importResponse := &resource.ImportStateResponse{State: importState}
	resourceUnderTest.ImportState(context.Background(), resource.ImportStateRequest{ID: "imported-group"}, importResponse)
	if importResponse.Diagnostics.HasError() {
		t.Fatalf("import diagnostics: %v", importResponse.Diagnostics)
	}

	readResponse := &resource.ReadResponse{State: importResponse.State}
	resourceUnderTest.Read(context.Background(), resource.ReadRequest{State: importResponse.State}, readResponse)
	if readResponse.Diagnostics.HasError() {
		t.Fatalf("import read diagnostics: %v", readResponse.Diagnostics)
	}
	var imported AccessGroupResourceModel
	if diagnostics := readResponse.State.Get(context.Background(), &imported); diagnostics.HasError() {
		t.Fatalf("decode imported state: %v", diagnostics)
	}
	if imported.ID.ValueString() != "imported-group" || imported.AccessGroup.ValueString() != "imported-group" {
		t.Fatalf("imported identity = %#v", imported)
	}
	if !imported.ModelNames.Equal(stringSet("a-model", "z-model")) {
		t.Fatalf("imported model_names = %v", imported.ModelNames)
	}
}

func TestAccessGroupUpgradeStateV0ListToV1Set(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	upgrader, ok := (&AccessGroupResource{}).UpgradeState(ctx)[0]
	if !ok {
		t.Fatal("missing v0 state upgrader")
	}
	v0JSON := []byte(`{"id":"legacy-group","access_group":"legacy-group","model_names":["z-model","a-model","z-model"]}`)
	response := resource.UpgradeStateResponse{}
	upgrader.StateUpgrader(ctx, resource.UpgradeStateRequest{RawState: &tfprotov6.RawState{JSON: v0JSON}}, &response)
	if response.Diagnostics.HasError() {
		t.Fatalf("upgrade diagnostics: %v", response.Diagnostics)
	}
	if response.DynamicValue == nil {
		t.Fatal("upgrader did not return state")
	}

	var upgradedJSON struct {
		ID          string   `json:"id"`
		AccessGroup string   `json:"access_group"`
		ModelNames  []string `json:"model_names"`
	}
	if err := json.Unmarshal(response.DynamicValue.JSON, &upgradedJSON); err != nil {
		t.Fatalf("decode upgraded JSON: %v", err)
	}
	if upgradedJSON.ID != "legacy-group" || upgradedJSON.AccessGroup != "legacy-group" {
		t.Fatalf("migration changed identity: %#v", upgradedJSON)
	}
	if !reflect.DeepEqual(upgradedJSON.ModelNames, []string{"a-model", "z-model"}) {
		t.Fatalf("upgraded model_names = %v", upgradedJSON.ModelNames)
	}

	// Decode the upgrader output against the v1 set schema, not merely as JSON,
	// to prove Terraform can consume the migrated state without recreation.
	schema := accessGroupTestSchema(t)
	raw, err := tftypes.ValueFromJSON(response.DynamicValue.JSON, schema.Type().TerraformType(ctx))
	if err != nil {
		t.Fatalf("decode upgraded state using v1 schema: %v", err)
	}
	state := tfsdk.State{Raw: raw, Schema: schema}
	var upgraded AccessGroupResourceModel
	if diagnostics := state.Get(ctx, &upgraded); diagnostics.HasError() {
		t.Fatalf("read upgraded v1 state: %v", diagnostics)
	}
	if !upgraded.ModelNames.Equal(stringSet("a-model", "z-model")) {
		t.Fatalf("v1 model_names = %v", upgraded.ModelNames)
	}
}

func TestAccessGroupUpgradeStatePreservesLegacyEmptyMembership(t *testing.T) {
	t.Parallel()

	upgrader := (&AccessGroupResource{}).UpgradeState(context.Background())[0]
	response := resource.UpgradeStateResponse{}
	upgrader.StateUpgrader(context.Background(), resource.UpgradeStateRequest{
		RawState: &tfprotov6.RawState{JSON: []byte(`{"id":"empty-group","access_group":"empty-group","model_names":[]}`)},
	}, &response)
	if response.Diagnostics.HasError() {
		t.Fatalf("empty state upgrade diagnostics: %v", response.Diagnostics)
	}
	var upgraded map[string]interface{}
	if err := json.Unmarshal(response.DynamicValue.JSON, &upgraded); err != nil {
		t.Fatalf("decode upgraded state: %v", err)
	}
	if modelNames, ok := upgraded["model_names"].([]interface{}); !ok || len(modelNames) != 0 {
		t.Fatalf("legacy empty model_names = %#v", upgraded["model_names"])
	}
}

func TestAccessGroupUpgradeStateRejectsUnavailableOrMalformedState(t *testing.T) {
	t.Parallel()

	upgrader := (&AccessGroupResource{}).UpgradeState(context.Background())[0]
	for name, rawState := range map[string]*tfprotov6.RawState{
		"unavailable":            nil,
		"invalid JSON":           {JSON: []byte(`{`)},
		"wrong model_names type": {JSON: []byte(`{"model_names":"gpt-4o"}`)},
	} {
		t.Run(name, func(t *testing.T) {
			response := resource.UpgradeStateResponse{}
			upgrader.StateUpgrader(context.Background(), resource.UpgradeStateRequest{RawState: rawState}, &response)
			if !response.Diagnostics.HasError() {
				t.Fatal("expected state upgrade error")
			}
		})
	}
}

func TestAccessGroupDataSourcesExposeUnorderedModelNames(t *testing.T) {
	t.Parallel()

	var singleResponse datasource.SchemaResponse
	(&AccessGroupDataSource{}).Schema(context.Background(), datasource.SchemaRequest{}, &singleResponse)
	if singleResponse.Diagnostics.HasError() {
		t.Fatalf("single data source schema diagnostics: %v", singleResponse.Diagnostics)
	}
	if _, ok := singleResponse.Schema.Attributes["model_names"].(datasourceschema.SetAttribute); !ok {
		t.Fatalf("single data source model_names type = %T, want schema.SetAttribute", singleResponse.Schema.Attributes["model_names"])
	}

	var listResponse datasource.SchemaResponse
	(&AccessGroupsListDataSource{}).Schema(context.Background(), datasource.SchemaRequest{}, &listResponse)
	if listResponse.Diagnostics.HasError() {
		t.Fatalf("list data source schema diagnostics: %v", listResponse.Diagnostics)
	}
	groups, ok := listResponse.Schema.Attributes["access_groups"].(datasourceschema.ListNestedAttribute)
	if !ok {
		t.Fatalf("access_groups schema type = %T", listResponse.Schema.Attributes["access_groups"])
	}
	if _, ok := groups.NestedObject.Attributes["model_names"].(datasourceschema.SetAttribute); !ok {
		t.Fatalf("list data source nested model_names type = %T, want schema.SetAttribute", groups.NestedObject.Attributes["model_names"])
	}
}

func TestAccessGroupDataSourceReadsUnorderedMembership(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		if request.Method != http.MethodGet || request.URL.Path != "/access_group/data-group/info" {
			http.NotFound(writer, request)
			return
		}
		_, _ = writer.Write([]byte(`{"access_group":"data-group","model_names":["z-model","a-model"]}`))
	}))
	defer server.Close()

	ctx := context.Background()
	dataSourceUnderTest := &AccessGroupDataSource{client: &Client{APIBase: server.URL, APIKey: "test-key", HTTPClient: server.Client()}}
	var schemaResponse datasource.SchemaResponse
	dataSourceUnderTest.Schema(ctx, datasource.SchemaRequest{}, &schemaResponse)
	raw, err := tftypes.ValueFromJSON(
		[]byte(`{"id":null,"access_group":"data-group","model_names":null}`),
		schemaResponse.Schema.Type().TerraformType(ctx),
	)
	if err != nil {
		t.Fatalf("build data source config: %v", err)
	}
	config := tfsdk.Config{Raw: raw, Schema: schemaResponse.Schema}
	readResponse := &datasource.ReadResponse{State: tfsdk.State{Raw: raw, Schema: schemaResponse.Schema}}
	dataSourceUnderTest.Read(ctx, datasource.ReadRequest{Config: config}, readResponse)
	if readResponse.Diagnostics.HasError() {
		t.Fatalf("data source read diagnostics: %v", readResponse.Diagnostics)
	}
	var data AccessGroupDataSourceModel
	if diagnostics := readResponse.State.Get(ctx, &data); diagnostics.HasError() {
		t.Fatalf("decode data source state: %v", diagnostics)
	}
	if data.ID.ValueString() != "data-group" || !data.ModelNames.Equal(stringSet("a-model", "z-model")) {
		t.Fatalf("data source state = %#v", data)
	}
}

func TestAccessGroupsListDataSourceReadsUnorderedMembership(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		if request.Method != http.MethodGet || request.URL.Path != "/access_group/list" {
			http.NotFound(writer, request)
			return
		}
		_, _ = writer.Write([]byte(`{"access_groups":[{"access_group":"data-group","model_names":["z-model","a-model"]}]}`))
	}))
	defer server.Close()

	ctx := context.Background()
	dataSourceUnderTest := &AccessGroupsListDataSource{client: &Client{APIBase: server.URL, APIKey: "test-key", HTTPClient: server.Client()}}
	var schemaResponse datasource.SchemaResponse
	dataSourceUnderTest.Schema(ctx, datasource.SchemaRequest{}, &schemaResponse)
	raw, err := tftypes.ValueFromJSON(
		[]byte(`{"id":null,"access_groups":null}`),
		schemaResponse.Schema.Type().TerraformType(ctx),
	)
	if err != nil {
		t.Fatalf("build list data source config: %v", err)
	}
	config := tfsdk.Config{Raw: raw, Schema: schemaResponse.Schema}
	readResponse := &datasource.ReadResponse{State: tfsdk.State{Raw: raw, Schema: schemaResponse.Schema}}
	dataSourceUnderTest.Read(ctx, datasource.ReadRequest{Config: config}, readResponse)
	if readResponse.Diagnostics.HasError() {
		t.Fatalf("list data source read diagnostics: %v", readResponse.Diagnostics)
	}
	var data AccessGroupsListDataSourceModel
	if diagnostics := readResponse.State.Get(ctx, &data); diagnostics.HasError() {
		t.Fatalf("decode list data source state: %v", diagnostics)
	}
	if data.ID.ValueString() != "access_groups" || len(data.AccessGroups) != 1 {
		t.Fatalf("list data source state = %#v", data)
	}
	if data.AccessGroups[0].AccessGroup.ValueString() != "data-group" || !data.AccessGroups[0].ModelNames.Equal(stringSet("a-model", "z-model")) {
		t.Fatalf("list data source item = %#v", data.AccessGroups[0])
	}
}

func TestAccessGroupModelIDsRemainDeferredWithoutReadIdentity(t *testing.T) {
	t.Parallel()

	var resourceResponse resource.SchemaResponse
	(&AccessGroupResource{}).Schema(context.Background(), resource.SchemaRequest{}, &resourceResponse)
	if _, ok := resourceResponse.Schema.Attributes["model_ids"]; ok {
		t.Fatal("model_ids must not be exposed until LiteLLM read endpoints preserve deployment identity")
	}

	var dataSourceResponse datasource.SchemaResponse
	(&AccessGroupDataSource{}).Schema(context.Background(), datasource.SchemaRequest{}, &dataSourceResponse)
	if _, ok := dataSourceResponse.Schema.Attributes["model_ids"]; ok {
		t.Fatal("data source unexpectedly exposes unreadable model_ids")
	}
}
