# litellm_credential (Data Source)

Reads non-sensitive LiteLLM credential metadata. `credential_values` is never exposed.

## Lookup by name

```hcl
data "litellm_credential" "existing" {
  credential_name = "openai-production"
}
```

This uses `GET /credentials/by_name/{credential_name}`. Credential names are safely path-escaped, including slashes, percent signs, spaces, Unicode, `?`, `#`, and traversal-like text.

## Lookup by model ID

```hcl
data "litellm_credential" "deployment" {
  # Retained as this data source's stable Terraform identity.
  credential_name = "production-deployment-credential"
  model_id        = litellm_model.production.model_id
}
```

When `model_id` is set, the provider uses LiteLLM v1.98's exact `GET /credentials/by_model/{model_id}` route. `model_id` is not appended as an ignored query parameter to the by-name route. LiteLLM synthesizes the response credential name for this lookup, so Terraform preserves the configured `credential_name` as the data source ID and stable HCL value.

## Argument Reference

* `credential_name` - (Required) Credential name for a by-name lookup and the stable Terraform identity for a by-model lookup.
* `model_id` - (Optional) Model deployment ID. When non-empty, selects the by-model route.

## Attribute Reference

* `id` - Stable identifier equal to the configured `credential_name`.
* `credential_info` - Computed heterogeneous metadata object.

## Security

The data source discards LiteLLM's `credential_values` response. Use `litellm_credential` when Terraform must manage known values, and protect Terraform state because resource-managed values are sensitive but stateful.
