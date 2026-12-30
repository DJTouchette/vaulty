package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/djtouchette/vaulty/internal/policy"
	"github.com/djtouchette/vaulty/internal/vault"
	"github.com/spf13/cobra"
)

func newTeamCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "team",
		Short: "Manage team sharing (recipients for the vault)",
		Long: `Add, list, or remove the age public keys that can decrypt the vault.

Adding or removing a key re-encrypts the vault for the new list straight away.`,
	}

	cmd.AddCommand(
		newTeamAddCmd(),
		newTeamListCmd(),
		newTeamRemoveCmd(),
	)

	return cmd
}

func newTeamAddCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "add <public-key-or-file>",
		Short: "Add a team member's age public key",
		Long: `Adds an age X25519 public key and re-encrypts the vault. Accepts a raw public
key (age1...) or a path to a file containing one.

The first key switches the vault from a passphrase to keys, so it has to be your
own: vaulty team add <your key file> --identity <your key file>`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			err := changeTeam(func(path string) error { return vault.AddRecipient(path, args[0]) })
			if err != nil {
				return err
			}
			fmt.Println("Recipient added, and the vault re-encrypted.")
			return nil
		},
	}
}

func newTeamListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List current vault recipients",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := policy.LoadOrDefault("")
			if err != nil {
				return err
			}

			recipients, err := vault.ListRecipients(resolveVaultPath(cfg.Vault.Path))
			if err != nil {
				return err
			}

			if len(recipients) == 0 {
				fmt.Println("No team recipients configured.")
				return nil
			}

			for _, r := range recipients {
				fmt.Println(r)
			}
			return nil
		},
	}
}

func newTeamRemoveCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "remove <public-key>",
		Short: "Remove a recipient",
		Long: `Removes a public key and re-encrypts the vault without it. Removing the last key
goes back to a passphrase.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			err := changeTeam(func(path string) error { return vault.RemoveRecipient(path, args[0]) })
			if err != nil {
				return err
			}
			fmt.Println("Recipient removed, and the vault re-encrypted.")
			fmt.Println("They may have kept an older copy, so rotate the secrets they could read.")
			return nil
		},
	}
}

// changeTeam edits the recipients list and re-encrypts the vault for it. It
// refuses a change that would leave the person making it unable to open the
// vault.
func changeTeam(change func(vaultPath string) error) error {
	cfg, err := policy.LoadOrDefault("")
	if err != nil {
		return err
	}
	path := resolveVaultPath(cfg.Vault.Path)

	// The vault may still be encrypted with a passphrase, so try both.
	h, err := openVault(path)
	if err != nil && currentIdentity() != "" {
		var passErr error
		if h, passErr = openWithPassphrase(path); passErr != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	defer h.Vault.Zero()

	err = vault.ChangeRecipients(path, func() error { return change(path) }, func() error {
		recipients, err := vault.ListRecipients(path)
		if err != nil {
			return err
		}
		if len(recipients) == 0 {
			h.Identity = ""
			if h.Passphrase == "" {
				if h.Passphrase, err = promptNewPassphrase(); err != nil {
					return err
				}
			}
			return h.save()
		}
		h.Identity = currentIdentity()
		if h.Identity == "" {
			return fmt.Errorf("a team vault opens with age keys, not the passphrase: pass --identity <your key file>, and add your own key first")
		}
		if err := vault.CanOpen(path, h.Identity); err != nil {
			return fmt.Errorf("this would lock you out, because %s is not one of the recipients: add your own key first", h.Identity)
		}
		h.Passphrase = ""
		return h.save()
	})
	if err != nil {
		return err
	}
	h.syncDaemon(cfg)
	noteSiblingVaults(path)
	return nil
}

// noteSiblingVaults points out vaults that share this recipients list but were
// not re-encrypted: named vaults live in one folder, with one list.
func noteSiblingVaults(path string) {
	path = vault.AbsPath(path)
	matches, _ := filepath.Glob(filepath.Join(filepath.Dir(path), "*.age"))
	for _, m := range matches {
		if m != path {
			fmt.Fprintf(os.Stderr, "Note: %s uses the same recipients list. It is re-encrypted the next time you change a secret in it.\n",
				strings.TrimSuffix(filepath.Base(m), ".age"))
		}
	}
}
