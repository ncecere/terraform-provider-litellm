# litellm_access_group (Resource)

Manages an access group in LiteLLM. Access groups define collections of models that can be referenced together when assigning model access to keys or teams.

## Example Usage

```hcl
resource "litellm_model" "gpt4" {
  model_name          = "gpt-4o-mini"
  custom_llm_provider = "openai"
  base_model          = "gpt-4o-mini"
}

resource "litellm_access_group" "example" {
  access_group = "basic-models"
  model_names  = [litellm_model.gpt4.model_name]
}
```

~> **Important:** `model_names` must contain at least one model that exists in LiteLLM. LiteLLM rejects unknown model names. Use resource references (as shown above) to ensure dependency ordering and that models are created before the access group.

### Multiple Models

```hcl
resource "litellm_model" "gpt4" {
  model_name          = "gpt-4o-mini"
  custom_llm_provider = "openai"
  base_model          = "gpt-4o-mini"
}

resource "litellm_model" "claude" {
  model_name          = "claude-sonnet"
  custom_llm_provider = "anthropic"
  base_model          = "claude-sonnet-4-20250514"
}

resource "litellm_access_group" "all_models" {
  access_group = "all-models"
  model_names  = [
    litellm_model.gpt4.model_name,
    litellm_model.claude.model_name,
  ]
}
```

## Argument Reference

The following arguments are supported:

- `access_group` - (Required, ForceNew) The name of the access group. Changing this value forces creation of a new resource.
- `model_names` - (Required) A non-empty set of model names to include in the access group. Each model must exist in LiteLLM. Order and duplicate values are ignored; existing list expressions remain valid and are converted to set semantics automatically.

## Attribute Reference

In addition to the arguments above, the following attributes are exported:

- `id` - The internal resource identifier.

## Compatibility

Provider state written before this change stored `model_names` as an ordered list. The provider migrates that state to an unordered set in place; the LiteLLM access group is not recreated. HCL such as `model_names = ["model-a", "model-b"]` remains valid, although consumers must now treat the exported value as a set (use `tolist(...)` only when a list is required).

## Deployment IDs

LiteLLM v1.98 accepts `model_ids` on create and update, but its access-group info and list responses return only deduplicated `model_names`. A deployment-ID selection therefore cannot be read back exactly. Updating the read-back names would also broaden membership to every deployment sharing those names. The provider intentionally defers `model_ids` until LiteLLM exposes stable deployment-ID membership through read endpoints.

## Import

Access groups can be imported using the access group name:

```shell
terraform import litellm_access_group.example <access-group-name>
```
