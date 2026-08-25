# litellm_team_member_add Resource

Manages an explicitly owned batch of members in a LiteLLM team.

> **Deprecated for new configurations:** prefer `for_each` with [`litellm_team_member`](team_member.md). The batch resource remains supported for existing state and HCL. It is useful when every member shares one `max_budget_in_team`, but the single-member resource has a simpler failure and import boundary.

## Minimal Example

```hcl
resource "litellm_team" "engineering" {
  team_alias = "engineering"
}

resource "litellm_team_member_add" "developers" {
  team_id = litellm_team.engineering.id

  member {
    user_email = "developer@example.com"
    role       = "user"
  }
}
```

At least one `member` block is required. Every block must contain a non-empty `user_id`, `user_email`, or both.

## Full Example

```hcl
resource "litellm_team_member_add" "engineering" {
  team_id            = litellm_team.engineering.id
  max_budget_in_team = 100

  member {
    user_id    = "developer-1"
    user_email = "developer-1@example.com"
    role       = "user"
  }

  member {
    user_id    = "lead-1"
    user_email = "lead-1@example.com"
    role       = "admin"
  }
}
```

`max_budget_in_team` is one shared Terraform attribute. When it is configured with a known number, the provider applies it to every owned member through LiteLLM's native member endpoints and refreshes it from the membership budget rows. When it is omitted (including an explicit Terraform `null`), budgets are unmanaged: refresh does not report budget drift, and update does not clear a remote budget. If a managed batch's owned members have different remote budgets, refresh returns a safe error because that state cannot be represented by this resource.

## Recommended `for_each` Migration

Existing resource addresses and state continue to work; no state upgrader or forced replacement is introduced. For new configurations, or when members need different budgets, use one resource instance per member:

```hcl
locals {
  engineering_members = {
    developer = {
      user_id    = "developer-1"
      user_email = "developer-1@example.com"
      role       = "user"
      budget     = 50
    }
    lead = {
      user_id    = "lead-1"
      user_email = "lead-1@example.com"
      role       = "admin"
      budget     = 100
    }
  }
}

resource "litellm_team_member" "engineering" {
  for_each = local.engineering_members

  team_id            = litellm_team.engineering.id
  user_id            = each.value.user_id
  user_email         = each.value.user_email
  role               = each.value.role
  max_budget_in_team = each.value.budget
}
```

Terraform cannot move one batch address to several resource addresses automatically. Back up state, remove only the batch address with `terraform state rm` (do not destroy it), import each remote membership into its new `for_each` address, and then verify a no-op plan. Perform those state operations together so there is no apply while ownership is temporarily absent, and never leave both resource types owning the same remote member.

## Argument Reference

- `team_id` - (Required, Forces replacement) Team ID.
- `max_budget_in_team` - (Optional) Maximum budget applied to every member owned by this resource. Omission is the backward-compatible unmanaged mode; `null` does not detect drift or clear remote budgets.

### `member` Block

One or more `member` blocks are required:

- `user_id` - (Optional) User ID. At least one identity field must be non-empty.
- `user_email` - (Optional) User email. At least one identity field must be non-empty.
- `role` - (Required) Team role: `admin` or `user`.

Identity values must be unique within the batch. Email identity follows LiteLLM v1.98's case-insensitive matching, so case-only email duplicates are rejected before any mutation and an existing unowned case alias is not adopted. The configured email spelling is preserved when it still resolves safely. If an ID-only block and an email-only block resolve to the same LiteLLM user, reconciliation stops with an error rather than silently merging or adopting the duplicate.

## Attribute Reference

- `id` - The historical resource ID, equal to `team_id`. It remains unchanged by this lifecycle implementation.

## Ownership and Drift

The resource owns only the member identities already recorded in its `member` state:

- `/team/info` is authoritative for owned membership, roles, and configured managed budgets. Omitted budgets remain unmanaged.
- Out-of-band role changes and removals of owned members appear in Terraform state and the next plan.
- Unrelated members added to the same team are never absorbed into this resource.
- Create and update refuse to adopt a matching member that is present remotely but is not already owned. Import that member explicitly instead.
- Additions complete before removals. A failed destination addition therefore does not revoke an existing membership.
- Role and configured budget changes use LiteLLM's native `/team/member_update` endpoint.
- LiteLLM v1.98 updates a non-current membership budget row in place. Before a budget write, the provider groups every `team_memberships.budget_id` reference, including unrelated members. It refuses a historical row shared with an unrelated member, updates a compatible all-owned group once in deterministic order, and rejects a shared group whose retained desired state is incompatible. A current team-default row (`budget_id == team_id`) is safe because v1.98 clones the updated member to a private budget row.

A malformed or partial `/team/info` response is not treated as an empty roster. Every membership row must include `budget_id` and must serialize `litellm_budget_table` as either an object or explicit JSON `null`; omission is a malformed partial response and never clears prior budget state. The provider returns an error and retains prior state. Exact HTTP 404 responses mean the team is absent; other failures, including a 500 response containing the text `404`, retain state and return a safe diagnostic.

After a successful write, authoritative reads are bounded to five attempts. Retryable cases include transient statuses, redacted transport failures, successful-response JSON decode failures, and transient partial shapes. Context cancellation, malformed remote identities, and permanent 4xx responses stop immediately. Diagnostics do not expose response bodies, request URLs, payloads, or transport causes.

## Partial Failures

LiteLLM performs member operations individually. LiteLLM v1.98 can create the `team_memberships` row and member budget before writing `members_with_roles`. If an add then fails, a newly matching membership row proves the operation's retained ownership even when the roster entry is absent. The provider stores the recoverable configured identity and budget, leaves the unconfirmed role unknown, and returns an error instead of orphaning or claiming success.

LiteLLM v1.98 has no safe native operation that inserts only the missing roster entry: retrying `/team/member_add` can create another budget, while `/team/member_update` cannot insert the member. A later apply therefore retains the owned orphan and gives cleanup guidance without sending either mutation. Destroy still calls `/team/member_delete` for the membership-only identity; after cleanup, apply can create it normally.

Other partial operations retain the confirmed owned subset so a later apply can retry safely. Removal failures are hard errors. A planned removal is not committed while that member remains remote, and destroy failures retain confirmed remaining identities in state.

## Import

### Exact composite import

Use the versioned composite form to reconstruct exactly the batch this resource should own:

```text
v1.<team>.<member>[,<member>...]
```

`<team>` and every identity value use unpadded URL-safe base64 (RFC 4648 base64url). Member tokens are:

- `i~<user-id>` - identify by user ID
- `e~<user-email>` - identify by email
- `b~<user-id>~<user-email>` - require both values to resolve to the same roster entry

For example, this ID owns `user-1` and `dev@example.com` in `team-1`:

```shell
terraform import litellm_team_member_add.example \
  'v1.dGVhbS0x.e~ZGV2QGV4YW1wbGUuY29t,i~dXNlci0x'
```

The token order is not significant. Import refresh reads roles and, when the imported unknown budget is resolved, the common member budget from `/team/info`; it rejects missing or ambiguous identities and does not adopt other team members.

The resource's stored `id` after import is still the decoded team ID, preserving existing state and avoiding replacement.

### Historical team-ID import

The historical plain team-ID form remains accepted for compatibility:

```shell
terraform import litellm_team_member_add.legacy '<team-id>'
```

A team ID alone cannot reconstruct member ownership. It therefore imports an explicitly empty owned roster with a warning and never adopts the team's current roster. Historical IDs beginning with `v1.` (for example, `v1.production`) remain plain team IDs unless the entire composite structure and every base64url component validate. A malformed composite-looking value likewise falls back to the historical empty-roster import, while an empty import ID is rejected. Use the versioned composite form when importing existing members. If configuration then proposes members that already exist remotely, update fails safely instead of adopting them.
