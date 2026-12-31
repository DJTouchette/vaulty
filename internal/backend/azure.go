package backend

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// azureName matches what Azure allows in vault and secret names. The vault name
// becomes part of the host that az sends its token to, so it is checked too.
var azureName = regexp.MustCompile(`^[0-9A-Za-z-]+$`)

// AzureBackend retrieves secrets from Azure Key Vault via the az CLI.
type AzureBackend struct {
	vault string // Key Vault name, without .vault.azure.net
}

// NewAzureBackend creates an AzureBackend. Returns an error if the vault name is
// missing or malformed, or if the az CLI is not installed.
func NewAzureBackend(vault string) (*AzureBackend, error) {
	if vault == "" {
		return nil, errors.New(`azure-key-vault needs a vault name — add azure_vault = "<name>" to the backend in your config`)
	}
	if !azureName.MatchString(vault) {
		return nil, fmt.Errorf("invalid azure_vault %q — use the vault's name, not its URL (my-vault, not https://my-vault.vault.azure.net)", vault)
	}
	if _, err := exec.LookPath("az"); err != nil {
		return nil, fmt.Errorf("az CLI not found — install it from https://learn.microsoft.com/cli/azure/install-azure-cli")
	}
	return &AzureBackend{vault: vault}, nil
}

func (a *AzureBackend) Name() string {
	return "azure-key-vault"
}

// List returns secret names from Azure Key Vault.
func (a *AzureBackend) List() ([]string, error) {
	out, err := runAz(a.CmdArgsList())
	if err != nil {
		return nil, fmt.Errorf("az keyvault secret list: %w", err)
	}

	var names []string
	if err := json.Unmarshal(out, &names); err != nil {
		return nil, fmt.Errorf("parsing az keyvault secret list output: %w", err)
	}
	return names, nil
}

// Get retrieves the current version of a secret from Azure Key Vault.
func (a *AzureBackend) Get(name string) (string, error) {
	if !azureName.MatchString(name) {
		hint := ""
		if fixed := strings.ReplaceAll(name, "_", "-"); azureName.MatchString(fixed) {
			hint = fmt.Sprintf(". Did you mean %q?", fixed)
		}
		return "", fmt.Errorf("%q can't be a Key Vault secret name — only letters, digits and hyphens are allowed%s", name, hint)
	}

	out, err := runAz(a.CmdArgsGet(name))
	if err != nil {
		return "", fmt.Errorf("az keyvault secret show: %w", err)
	}
	// az prints nothing at all for a null value.
	var value string
	if len(bytes.TrimSpace(out)) > 0 {
		if err := json.Unmarshal(out, &value); err != nil {
			// Not wrapped: the output is the secret.
			return "", errors.New("parsing az keyvault secret show output: not a JSON string")
		}
	}
	if value == "" {
		return "", fmt.Errorf("secret %q has no value in Key Vault %q", name, a.vault)
	}
	return value, nil
}

// CmdArgsList returns the command arguments that would be used for List.
// Exported for testing without running the CLI.
func (a *AzureBackend) CmdArgsList() []string {
	return []string{"keyvault", "secret", "list", "--vault-name=" + a.vault,
		"--query", "[].name", "--output", "json"}
}

// CmdArgsGet returns the command arguments that would be used for Get. JSON
// output keeps line breaks and trailing whitespace exactly. The name is joined
// to its flag because it may start with a hyphen.
// Exported for testing without running the CLI.
func (a *AzureBackend) CmdArgsGet(name string) []string {
	return []string{"keyvault", "secret", "show", "--vault-name=" + a.vault, "--name=" + name,
		"--query", "value", "--output", "json"}
}

func runAz(args []string) ([]byte, error) {
	cmd := exec.Command("az", args...)
	cmd.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return strings.EqualFold(name, "VAULTY_PASSPHRASE") || strings.EqualFold(name, "VAULTY_IDENTITY")
	})
	// The second one keeps the warning checked for below visible.
	cmd.Env = append(cmd.Env, "PYTHONIOENCODING=utf-8", "AZURE_CORE_ONLY_SHOW_ERRORS=false")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	out, err := cmd.Output()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		switch {
		case strings.Contains(msg, "az login"):
			return nil, fmt.Errorf("not signed in to Azure, or the sign-in expired — run 'az login' and try again\n%s", msg)
		case msg != "":
			return nil, fmt.Errorf("%w\n%s", err, msg)
		}
		return nil, err
	}
	// Some az installs ignore PYTHONIOENCODING. Those write in the system's
	// encoding, and drop what it can't hold with only a warning.
	if !utf8.Valid(out) || strings.Contains(stderr.String(), "Unable to encode the output") {
		return nil, errors.New("az could not print the result as UTF-8, so characters would be lost — switch your terminal or system locale to UTF-8 and try again")
	}
	return out, nil
}

// azureLocalName turns a Key Vault secret name into an environment variable
// name: DATABASE-URL becomes DATABASE_URL. Key Vault names can't contain
// underscores, so nothing is lost. Letter case is kept.
func azureLocalName(name string) string {
	name = strings.ReplaceAll(name, "-", "_")
	if name != "" && name[0] >= '0' && name[0] <= '9' {
		name = "_" + name // a variable can't start with a digit
	}
	return name
}
