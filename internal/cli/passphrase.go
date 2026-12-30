package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/djtouchette/vaulty/internal/daemon"
	"github.com/djtouchette/vaulty/internal/policy"
	"github.com/djtouchette/vaulty/internal/vault"
	"golang.org/x/term"
)

// vaultHandle holds an opened vault and whatever opened it.
type vaultHandle struct {
	Vault      *vault.Vault
	Path       string
	Passphrase string // empty when opened with an identity
	Identity   string // absolute path; empty when opened with a passphrase
}

// noPrompt is set where standard input belongs to a protocol.
var noPrompt bool

// startPassphrase is handed to a background daemon by the process starting it.
var startPassphrase string

// resolveVaultPath returns the vault file path, taking the --vault flag into account.
func resolveVaultPath(basePath string) string {
	return vault.ResolveVaultPath(vaultName, basePath)
}

// currentIdentity returns the age identity file in use, if any.
func currentIdentity() string {
	id := identityFile
	if id == "" {
		id = os.Getenv("VAULTY_IDENTITY")
	}
	if id == "" {
		return ""
	}
	return vault.AbsPath(id)
}

// openVault opens the vault using the best available method:
// 1. --identity flag (age private key file)
// 2. VAULTY_IDENTITY env var
// 3. OS keychain passphrase
// 4. VAULTY_PASSPHRASE env var
// 5. Interactive passphrase prompt
func openVault(vaultPath string) (*vaultHandle, error) {
	if identity := currentIdentity(); identity != "" {
		v, err := vault.OpenWithIdentity(vaultPath, identity)
		if err != nil {
			return nil, err
		}
		return &vaultHandle{Vault: v, Path: vaultPath, Identity: identity}, nil
	}
	return openWithPassphrase(vaultPath)
}

func openWithPassphrase(vaultPath string) (*vaultHandle, error) {
	pass, err := getPassphrase(vaultPath)
	if err != nil {
		return nil, err
	}
	v, err := vault.Open(vaultPath, pass)
	if err != nil {
		return nil, err
	}
	return &vaultHandle{Vault: v, Path: vaultPath, Passphrase: pass}, nil
}

// reopen opens the same vault again with the same credentials.
func (h *vaultHandle) reopen() (*vault.Vault, error) {
	if h.Identity != "" {
		return vault.OpenWithIdentity(h.Path, h.Identity)
	}
	return vault.Open(h.Path, h.Passphrase)
}

// save writes the vault. Call syncDaemon once the policy is written too.
func (h *vaultHandle) save() error { return h.Vault.Save(h.Path, h.Passphrase) }

func (h *vaultHandle) source() daemon.Source {
	return daemon.Source{Path: h.Path, Passphrase: h.Passphrase, Identity: h.Identity}
}

// syncDaemon has a running daemon take the saved vault, and the policies of the
// named secrets, so a change is usable at once. Only those: other edits to the
// policy file may not be the user's. The change is already on disk, so a problem
// here is a warning.
func (h *vaultHandle) syncDaemon(cfg *policy.Config, names ...string) {
	if _, err := h.reloadDaemon(cfg, false, names); err != nil && !errors.Is(err, errNotRunning) {
		fmt.Fprintf(os.Stderr, "Warning: the running daemon did not take this change (%v). Restart it to apply it.\n", err)
	}
}

// reloadDaemon returns the policy changes the daemon applied.
func (h *vaultHandle) reloadDaemon(cfg *policy.Config, all bool, names []string) ([]string, error) {
	st, running := daemon.Running()
	if !running {
		return nil, errNotRunning
	}
	if st.Socket == "" && st.Port == 0 {
		return nil, errors.New("it is an older version")
	}
	resp, err := daemon.NewClient(st.Socket, st.Port).Reload(h.source(), all, names)
	if err != nil {
		return nil, err
	}
	if ours, err := filepath.Abs(cfg.Path()); err == nil && (all || len(names) > 0) && ours != resp.ConfigPath {
		fmt.Fprintf(os.Stderr, "Warning: the running daemon reads its policy from %s, but this command used %s.\n", resp.ConfigPath, ours)
	}
	return resp.Changes, nil
}

// getPassphrase tries to retrieve the vault passphrase from (in order):
// 1. OS keychain
// 2. VAULTY_PASSPHRASE env var
// 3. Interactive terminal prompt
func getPassphrase(vaultPath string) (string, error) {
	service := vault.DefaultService()
	account := vault.KeyringAccount(vaultPath)

	if pass, err := vault.GetPassphrase(service, account); err == nil {
		return pass, nil
	}
	if startPassphrase != "" {
		return startPassphrase, nil
	}
	if pass := os.Getenv("VAULTY_PASSPHRASE"); pass != "" {
		return pass, nil
	}
	pass, err := promptSecret("Passphrase: ")
	if err != nil {
		return "", fmt.Errorf("reading passphrase: %w (save it with 'vaulty keychain save', or set VAULTY_PASSPHRASE)", err)
	}
	return pass, nil
}

// stdinIsPiped reports whether a value is being piped or redirected in. The null
// device, which is what a tool without a terminal gets, is neither.
func stdinIsPiped() bool {
	info, err := os.Stdin.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice == 0
}

// promptSecret asks for a hidden value. The label goes to stderr, because
// stdout may be captured. When a value is piped in, the question goes to the
// terminal itself, so 'pass show key | vaulty set KEY' can still ask for the
// passphrase.
func promptSecret(label string) (string, error) {
	in := os.Stdin
	if noPrompt {
		return "", errors.New("cannot ask for it here")
	}
	if !term.IsTerminal(int(in.Fd())) {
		if !stdinIsPiped() {
			return "", errors.New("no terminal to ask on")
		}
		tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
		if err != nil {
			return "", errors.New("no terminal to ask on")
		}
		defer tty.Close()
		in = tty
	}
	fmt.Fprint(os.Stderr, label)
	raw, err := term.ReadPassword(int(in.Fd()))
	fmt.Fprintln(os.Stderr)
	return string(raw), err
}

// readSecretValue reads a new secret value: everything piped in, less one
// trailing newline, or a hidden prompt.
func readSecretValue(label string) (string, error) {
	var value string
	if stdinIsPiped() {
		data, err := io.ReadAll(os.Stdin)
		if err != nil {
			return "", fmt.Errorf("reading value: %w", err)
		}
		value = strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r")
	} else {
		var err error
		if value, err = promptSecret(label); err != nil {
			return "", fmt.Errorf("reading value: %w", err)
		}
	}
	if value == "" {
		return "", errors.New("secret value cannot be empty")
	}
	return value, nil
}
