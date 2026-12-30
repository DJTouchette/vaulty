package cli

import (
	"fmt"

	"github.com/djtouchette/vaulty/internal/policy"
	"github.com/spf13/cobra"
)

func newRotateCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "rotate <name>",
		Short: "Rotate a secret's value",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]

			cfg, err := policy.LoadOrDefault("")
			if err != nil {
				return err
			}

			vaultPath := resolveVaultPath(cfg.Vault.Path)
			h, err := openVault(vaultPath)
			if err != nil {
				return err
			}
			defer h.Vault.Zero()

			if !h.Vault.Has(name) {
				return fmt.Errorf("secret %s not found", name)
			}

			newValue, err := readSecretValue("New value: ")
			if err != nil {
				return err
			}

			h.Vault.Set(name, newValue)

			if err := h.save(); err != nil {
				return err
			}
			h.syncDaemon(cfg)

			fmt.Printf("Secret %s rotated.\n", name)
			return nil
		},
	}

	return cmd
}
