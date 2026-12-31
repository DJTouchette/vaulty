# T-164: Azure Key Vault Backend

**Epic:** 16 — Cloud Provider Integrations
**Status:** done
**Priority:** P1

## Description

Add an Azure Key Vault backend that shells out to the `az` CLI to list and retrieve secrets. Key Vault names can't contain underscores, so a pulled secret is stored under a name that works as an environment variable.

## Acceptance Criteria

- [x] `AzureBackend` struct implements `SecretBackend` interface
- [x] Uses `exec.Command` to call `az keyvault secret list` and `show`
- [x] `azure_vault` sets the vault, and `backend list` shows it
- [x] `DATABASE-URL` is stored as `DATABASE_URL`, without replacing a secret from elsewhere
- [x] Multi-line values are kept exactly
- [x] Clear errors when `az` is missing or not signed in
- [x] Command argument construction is tested
- [x] CLI availability error is tested
