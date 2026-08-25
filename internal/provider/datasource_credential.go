package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var _ datasource.DataSource = &CredentialDataSource{}

func NewCredentialDataSource() datasource.DataSource {
	return &CredentialDataSource{}
}

type CredentialDataSource struct {
	client *Client
}

type CredentialDataSourceModel struct {
	ID             types.String  `tfsdk:"id"`
	CredentialName types.String  `tfsdk:"credential_name"`
	ModelID        types.String  `tfsdk:"model_id"`
	CredentialInfo types.Dynamic `tfsdk:"credential_info"`
}

func (d *CredentialDataSource) Metadata(ctx context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_credential"
}

func (d *CredentialDataSource) Schema(ctx context.Context, req datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Retrieves non-sensitive information about a LiteLLM credential by name or through the exact model lookup route.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Description: "Stable data source identifier (same as the configured credential_name).",
				Computed:    true,
			},
			"credential_name": schema.StringAttribute{
				Description: "Name of the credential to retrieve. Retained as the stable identity when model_id selects the model lookup route.",
				Required:    true,
			},
			"model_id": schema.StringAttribute{
				Description: "Optional model deployment ID. When set, lookup uses /credentials/by_model/{model_id}; it is not a filter on the name route.",
				Optional:    true,
			},
			"credential_info": schema.DynamicAttribute{
				Description: "Additional heterogeneous information about the credential.",
				Computed:    true,
			},
		},
	}
}

func (d *CredentialDataSource) Configure(ctx context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}

	client, ok := req.ProviderData.(*Client)
	if !ok {
		resp.Diagnostics.AddError(
			"Unexpected Data Source Configure Type",
			fmt.Sprintf("Expected *Client, got: %T.", req.ProviderData),
		)
		return
	}
	d.client = client
}

func (d *CredentialDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var data CredentialDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	credentialName := data.CredentialName.ValueString()
	endpoint := credentialByNamePath(credentialName)
	lookupByModel := !data.ModelID.IsNull() && !data.ModelID.IsUnknown() && data.ModelID.ValueString() != ""
	if lookupByModel {
		endpoint = credentialByModelPath(data.ModelID.ValueString())
	}

	var result credentialAPIResponse
	if err := readCredentialDataSourceWithRetry(ctx, d.client, endpoint, &result, 8); err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to read credential: %s", err))
		return
	}
	remote, err := decodeCredentialResponse(result)
	if err != nil {
		resp.Diagnostics.AddError("Client Error", "LiteLLM returned a malformed credential response.")
		return
	}
	if !lookupByModel && remote.name != credentialName {
		resp.Diagnostics.AddError("Client Error", "LiteLLM returned a credential identity that did not match the requested data source.")
		return
	}
	info, err := credentialJSONToDynamic(remote.info)
	if err != nil {
		resp.Diagnostics.AddError("Client Error", "LiteLLM returned credential metadata that could not be represented safely.")
		return
	}

	// The by-model endpoint synthesizes a response credential_name unrelated to
	// the caller's historical name argument. Preserve configured identity for
	// state/HCL compatibility while using the exact endpoint semantics.
	data.ID = types.StringValue(credentialName)
	data.CredentialInfo = info
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func readCredentialDataSourceWithRetry(ctx context.Context, client *Client, endpoint string, result *credentialAPIResponse, maxRetries int) error {
	var err error
	delay := time.Second
	maxDelay := 10 * time.Second
	for attempt := 0; attempt < maxRetries; attempt++ {
		*result = credentialAPIResponse{}
		err = client.DoRequestWithResponse(ctx, http.MethodGet, endpoint, nil, result)
		if err == nil {
			return nil
		}
		if !IsAPIErrorStatus(err, http.StatusNotFound) {
			return err
		}
		if attempt < maxRetries-1 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(delay):
			}
			delay *= 2
			if delay > maxDelay {
				delay = maxDelay
			}
		}
	}
	if err == nil {
		return errors.New("credential lookup failed without a response")
	}
	return err
}
