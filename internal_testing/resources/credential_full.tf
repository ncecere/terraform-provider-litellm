# litellm_credential - Full
# All attributes populated

resource "litellm_credential" "full" {
  credential_name = "test-cred-full"

  credential_info = {
    description = "Full test credential"
    provider    = "openai"
    enabled     = true
    labels      = ["test", "full"]
  }

  credential_values = {
    api_key  = "sk-fake-credential-key-full"
    api_base = "https://api.openai.com/v1"
    oauth = {
      client_id     = "fake-client"
      client_secret = "fake-secret"
    }
  }
}

output "credential_full_id" {
  value = litellm_credential.full.id
}
