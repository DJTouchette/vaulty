package backend

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// fakeAz puts an az on PATH that runs the given shell script.
func fakeAz(t *testing.T, script string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in for az is a shell script")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "az"), []byte("#!/bin/sh\n"+script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestAzureBackendCmdArgs(t *testing.T) {
	b := &AzureBackend{vault: "my-vault"}

	listArgs := b.CmdArgsList()
	assertContains(t, listArgs, "--vault-name=my-vault")
	assertContains(t, listArgs, "--query", "[].name")
	assertContains(t, listArgs, "--output", "json")

	getArgs := b.CmdArgsGet("DATABASE-URL")
	assertContains(t, getArgs, "--vault-name=my-vault")
	assertContains(t, getArgs, "--name=DATABASE-URL")
	assertContains(t, getArgs, "--query", "value")
	assertContains(t, getArgs, "--output", "json")
}

func TestAzureBackendMissingCLI(t *testing.T) {
	t.Setenv("PATH", t.TempDir())

	_, err := NewBackend(BackendConfig{Type: "azure-key-vault", AzureVault: "my-vault"})
	if err == nil {
		t.Fatal("expected error when az CLI is not found")
	}
	if !strings.Contains(err.Error(), "az CLI not found") {
		t.Errorf("error = %q, want mention of 'az CLI not found'", err)
	}
}

func TestAzureBackendVaultName(t *testing.T) {
	for _, name := range []string{"", "https://my-vault.vault.azure.net", "evil.example/"} {
		_, err := NewAzureBackend(name)
		if err == nil || !strings.Contains(err.Error(), "azure_vault") {
			t.Errorf("NewAzureBackend(%q) error = %v, want mention of azure_vault", name, err)
		}
	}
}

func TestAzureBackendList(t *testing.T) {
	fakeAz(t, `echo '["DATABASE-URL", "API-KEY"]'`)
	b, err := NewBackend(BackendConfig{Type: "azure-key-vault", AzureVault: "my-vault"})
	if err != nil {
		t.Fatal(err)
	}
	names, err := b.List()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(names, []string{"DATABASE-URL", "API-KEY"}) {
		t.Errorf("List() = %v", names)
	}
}

func TestAzureBackendGetKeepsValueExact(t *testing.T) {
	fakeAz(t, `echo "a warning" >&2
cat <<'END'
"-----BEGIN KEY-----\nline-one\r\n  \"two\" \\n pässwörd\n-----END KEY-----\n\n"
END
`)
	value, err := (&AzureBackend{vault: "v"}).Get("PEM")
	if err != nil {
		t.Fatal(err)
	}
	if want := "-----BEGIN KEY-----\nline-one\r\n  \"two\" \\n pässwörd\n-----END KEY-----\n\n"; value != want {
		t.Errorf("Get() = %q, want %q", value, want)
	}
}

func TestAzureBackendGetErrors(t *testing.T) {
	tests := []struct{ name, script, want string }{
		{"not signed in", `echo "ERROR: Please run 'az login' to setup account." >&2; exit 1`, "not signed in to Azure"},
		{"not found", `echo "ERROR: (SecretNotFound) no such secret" >&2; exit 3`, "SecretNotFound"},
		{"silent failure", `exit 1`, "exit status 1"},
		{"no value", ``, "has no value"},
		{"empty value", `echo '""'`, "has no value"},
		{"wrong encoding", `printf '"hunter2-\344"\n'`, "UTF-8"},
		{"dropped characters", `echo "WARNING: Unable to encode the output with cp1252 encoding. Unsupported characters are discarded." >&2; echo '"hunter2-"'`, "UTF-8"},
		{"not JSON", `echo hunter2`, "not a JSON string"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fakeAz(t, tt.script)
			_, err := (&AzureBackend{vault: "v"}).Get("KEY")
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want mention of %q", err, tt.want)
			}
			if strings.Contains(err.Error(), "hunter2") {
				t.Errorf("the error shows the value: %v", err)
			}
		})
	}
}

func TestAzureBackendGetBadName(t *testing.T) {
	_, err := (&AzureBackend{vault: "v"}).Get("DATABASE_URL")
	if err == nil || !strings.Contains(err.Error(), `Did you mean "DATABASE-URL"?`) {
		t.Errorf("error = %v, want it to suggest DATABASE-URL", err)
	}
	if _, err := (&AzureBackend{vault: "v"}).Get("a/b"); err == nil {
		t.Error("a/b was accepted")
	}
}

func TestAzureBackendHidesVaultCredentials(t *testing.T) {
	t.Setenv("VAULTY_PASSPHRASE", "master-passphrase")
	t.Setenv("VAULTY_IDENTITY", "/keys/me.txt")
	fakeAz(t, `echo "\"[$VAULTY_PASSPHRASE$VAULTY_IDENTITY]\""`)
	value, err := (&AzureBackend{vault: "v"}).Get("KEY")
	if err != nil {
		t.Fatal(err)
	}
	if value != "[]" {
		t.Errorf("az was given the vault credentials: %q", value)
	}
}

func TestLocalName(t *testing.T) {
	tests := []struct{ backend, name, want string }{
		{"azure-key-vault", "DATABASE-URL", "DATABASE_URL"},
		{"azure-key-vault", "stripe-Key", "stripe_Key"},
		{"azure-key-vault", "TOKEN", "TOKEN"},
		{"azure-key-vault", "2FA-KEY", "_2FA_KEY"},
		{"aws-secrets-manager", "prod/db-url", "prod/db-url"},
	}
	for _, tt := range tests {
		if got := LocalName(tt.backend, tt.name); got != tt.want {
			t.Errorf("LocalName(%q, %q) = %q, want %q", tt.backend, tt.name, got, tt.want)
		}
	}
}
