# litellm_organization_member Resource

Manages one user membership in a LiteLLM organization. Removing this resource removes the membership but does not delete the LiteLLM user.

LiteLLM's organization member API also creates an internal user when neither the supplied `user_id` nor `user_email` identifies an existing user. The provider uses that API behavior; it does not make a separate user-creation request.

## Example Usage

### Existing user ID

```hcl
resource "litellm_organization" "company" {
  organization_alias = "my-company"
}

resource "litellm_organization_member" "admin" {
  organization_id            = litellm_organization.company.id
  user_id                    = "admin-user"
  role                       = "org_admin"
  max_budget_in_organization = 500
}
```

### Resolve or create by email

```hcl
resource "litellm_organization_member" "viewer" {
  organization_id = litellm_organization.company.id
  user_email      = "viewer@example.com"
  role            = "internal_user_viewer"
}
```

After an email-only create, LiteLLM's resolved `user_id` is stored in state and used as the canonical membership identity.

## Argument Reference

- `organization_id` - (Required, ForceNew) Organization ID.
- `user_id` - (Optional, Computed, ForceNew) User ID to resolve or create. At least one of `user_id` and `user_email` must be a non-empty known value. When both are configured, LiteLLM looks up `user_id` first, then falls back to an existing `user_email` if that ID does not exist. If the fallback resolves a different canonical ID, the provider retains that membership in state and reports the mismatch rather than losing the created object.
- `user_email` - (Optional, ForceNew) Email used to resolve or create the user. Once a `user_id` is resolved, this resource does not manage changes to the user's email.
- `role` - (Required) Organization-scoped role. LiteLLM v1.98.0 accepts exactly `org_admin`, `internal_user`, and `internal_user_viewer`. Global roles such as `proxy_admin` and `proxy_admin_viewer` are not valid organization membership roles.
- `max_budget_in_organization` - (Optional) Maximum spend for this user within the organization. LiteLLM v1.98.0 declares this field on the add request but does not persist it there, so the provider follows a successful add with `/organization/member_update`. Role and budget changes are updated in place.

~> **Budget removal:** LiteLLM v1.98.0 ignores `max_budget_in_organization = null` on member update. To avoid reporting a clear that did not occur, removing a previously managed value returns an error without sending an update. Replace the membership (for example, with `terraform apply -replace=litellm_organization_member.example`) to remove its effective member budget.

## Attribute Reference

- `id` - Canonical composite membership ID in `organization_id:user_id` form.

Reads use the membership's authoritative `user_role` and nested `litellm_budget_table.max_budget`. LiteLLM v1.98.0 can return a null nested budget relation from `/organization/info` even when `budget_id` is set; in that case the provider reads the same budget row through `/budget/info`.

## Import

Import using the canonical organization and user IDs:

```shell
terraform import litellm_organization_member.example '<organization_id>:<user_id>'
```

Both components must be non-empty. Email-specific import syntax is not supported; resolve the user's ID first. A `user_id` itself may be an email-shaped string if that is its actual LiteLLM ID.
