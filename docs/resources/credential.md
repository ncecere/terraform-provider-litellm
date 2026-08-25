# litellm_credential (Resource)

Manages a reusable LiteLLM credential. The provider owns only keys configured in `credential_info` and `credential_values`; LiteLLM- or operator-added keys are not copied into that ownership.

## Example Usage

### Minimal credential-values example

```hcl
resource "litellm_credential" "minimal" {
  credential_name = "openai-production"

  # LiteLLM requires this object in create and patch requests. It can be
  # omitted for compatibility; the provider then sends an empty object.
  credential_info = {}

  credential_values = {
    api_key = var.openai_api_key
  }
}
```

### Model-derived alternative

Use `model_id` instead of a non-empty `credential_values` object. LiteLLM copies the deployment's credentials when it creates the stored credential.

```hcl
resource "litellm_credential" "from_model" {
  credential_name = "copied-model-credential"
  credential_info = {
    source = "deployment"
  }
  model_id = litellm_model.production.model_id
}
```

### Full heterogeneous example

LiteLLM v1.98 accepts heterogeneous dictionaries, including nested objects, lists, numbers, and booleans.

```hcl
resource "litellm_credential" "full" {
  credential_name = "azure-openai-production"

  credential_info = {
    provider    = "azure"
    environment = "production"
    enabled     = true
    labels      = ["customer-facing", "priority"]
    retry_count = 3
  }

  credential_values = {
    api_key     = var.azure_openai_key
    api_base    = var.azure_openai_endpoint
    api_version = "2024-10-21"
    oauth = {
      client_id     = var.azure_client_id
      client_secret = var.azure_client_secret
    }
  }
}
```

## Argument Reference

* `credential_name` - (Required, Forces replacement) Credential name. Names are safely path-escaped, including names containing slashes, percent signs, spaces, Unicode, `?`, `#`, or traversal-like text.
* `credential_info` - (Optional) Heterogeneous metadata object. LiteLLM requires this object on both create and patch; omission is retained for HCL compatibility and is sent as `{}`.
* `credential_values` - (Optional, Sensitive) Heterogeneous object containing credential values. On create, configure either a non-empty `credential_values` object or a non-empty `model_id`, not both.
* `model_id` - (Optional, Create-only) Deployment ID from which LiteLLM copies values. Changing, adding, or removing a known `model_id` forces replacement because LiteLLM does not persist this source on the credential and PATCH cannot change it.

## Attribute Reference

* `id` - Credential identifier, equal to `credential_name`.

## Map ownership, updates, and clearing

Ownership is selective:

* Configured keys are owned. API-added keys are ignored during refresh and are not silently added to configuration ownership.
* Adds and value changes use PATCH. API-added nested keys inside an owned object are preserved when they can be read safely.
* Removing a nested key is persisted by replacing that configured top-level value through PATCH.
* LiteLLM PATCH merges the two top-level dictionaries and cannot remove an omitted top-level key. Removing a previously owned top-level key, omitting its formerly configured object, or changing it to explicit `{}` therefore plans resource replacement. The replacement is intentional and can also remove unmanaged keys on that credential.
* Explicit empty objects are sent as `{}`; the provider never treats an explicit clear as omission.

Review replacement plans carefully, especially when other systems add keys to the same credential.

## Masking and drift

LiteLLM masks sensitive response leaves. The provider preserves a prior owned value only when the returned mask exactly corresponds to that same leaf. It never writes a mask into state as a real credential value. Unmasked changes, such as an out-of-band `api_base` edit, are written to refreshed sensitive state so Terraform reports drift.

If an API-added nested value is masked and must be carried through an in-place update, the update fails before PATCH rather than sending the mask back as a secret or dropping unmanaged data.

Terraform state still contains configured `credential_values`. Use an encrypted, access-controlled state backend.

## Import

Import by exact credential name:

```shell
terraform import litellm_credential.example 'team/openai credential%prod'
```

Import is deliberately metadata-only:

* `credential_info` is reconstructed from the readable API response.
* `credential_values` remains null; masked values are never imported into state.
* `model_id` remains null because LiteLLM uses it only during create and does not persist it on the stored credential.

After import, add the exact `credential_info` keys Terraform should own. Add known `credential_values` only when you intend Terraform to own and PATCH those keys. A legacy or synthetic import state that claims unknown secret ownership fails with actionable diagnostics rather than accepting masks, echoing secrets, or partially changing state.
