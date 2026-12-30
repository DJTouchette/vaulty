package cli

import (
	"fmt"
	"os"
	"strings"

	"github.com/djtouchette/vaulty/internal/policy"
	"github.com/spf13/cobra"
)

// policyFlags are the limits shared by set and allow.
type policyFlags struct{ domains, commands, description string }

func (f *policyFlags) register(cmd *cobra.Command) {
	cmd.Flags().StringVar(&f.description, "description", "", "description of what this secret is for (shown to agents)")
	cmd.Flags().StringVar(&f.domains, "domains", "", "hosts it may be sent to (comma-separated)")
	cmd.Flags().StringVar(&f.commands, "commands", "", "commands that may use it (comma-separated)")
}

// apply changes only the settings given on the command line.
func (f *policyFlags) apply(cmd *cobra.Command, cfg *policy.Config, name string) error {
	sp := cfg.GetSecretPolicy(name)
	if !cfg.HasPolicy(name) {
		if cmd.Name() == "allow" && f.domains == "" && f.commands == "" {
			return fmt.Errorf("%s has no limits yet: pass --domains or --commands", name)
		}
		sp.Vault = vaultName // so exec and proxy know where to look
	}
	if cmd.Flags().Changed("description") {
		sp.Description = f.description
	}
	if cmd.Flags().Changed("domains") {
		sp.AllowedDomains = splitTrim(f.domains)
	}
	if cmd.Flags().Changed("commands") {
		sp.AllowedCommands = splitTrim(f.commands)
	}
	cfg.SetSecretPolicy(name, sp)
	if err := cfg.Write(); err != nil {
		return fmt.Errorf("writing config: %w", err)
	}
	if len(sp.AllowedDomains) == 0 && len(sp.AllowedCommands) == 0 {
		fmt.Fprintf(os.Stderr, "Warning: %s has no limits, so any command can use it and it can be sent to any https host. Limit it with 'vaulty allow %s --domains <host>' or '--commands <program>'.\n", name, name)
	}
	return nil
}

func newSetCmd() *cobra.Command {
	var (
		value string
		flags policyFlags
	)

	cmd := &cobra.Command{
		Use:   "set <name>",
		Short: "Add or update a secret",
		Long:  "Stores a secret and the limits on its use. For a secret that already exists, limits you don't mention stay as they are.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]

			cfg, err := policy.LoadOrDefault("")
			if err != nil {
				return err
			}
			if value == "" {
				if value, err = readSecretValue("Enter value: "); err != nil {
					return err
				}
			}

			h, err := openVault(resolveVaultPath(cfg.Vault.Path))
			if err != nil {
				return err
			}
			defer h.Vault.Zero()

			h.Vault.Set(name, value)
			if err := h.save(); err != nil {
				return err
			}
			if err := flags.apply(cmd, cfg, name); err != nil {
				return err
			}
			h.syncDaemon(cfg, name)

			fmt.Printf("Secret %s stored. It may be used for: %s.\n", name, cfg.Describe(name))
			return nil
		},
	}

	cmd.Flags().StringVar(&value, "value", "", "secret value (visible in your shell history; prefer the prompt or stdin)")
	flags.register(cmd)
	return cmd
}

func newAllowCmd() *cobra.Command {
	var flags policyFlags

	cmd := &cobra.Command{
		Use:   "allow <name>",
		Short: "Change what a secret may be used for",
		Long: `Changes a secret's limits without changing its value.

A list you give replaces the old one, and one you don't mention stays as it is.
A secret with only domains cannot be used by commands, and the other way round.`,
		Example: "  vaulty allow STRIPE_KEY --domains api.stripe.com\n  vaulty allow DATABASE_URL --commands psql,prisma",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			if !cmd.Flags().Changed("domains") && !cmd.Flags().Changed("commands") && !cmd.Flags().Changed("description") {
				return fmt.Errorf("nothing to change: pass --domains, --commands or --description")
			}

			cfg, err := policy.LoadOrDefault("")
			if err != nil {
				return err
			}
			h, err := openVault(resolveVaultPath(cfg.Vault.Path))
			if err != nil {
				return err
			}
			defer h.Vault.Zero()
			if !h.Vault.Has(name) {
				return fmt.Errorf("secret %s not found", name)
			}
			if err := flags.apply(cmd, cfg, name); err != nil {
				return err
			}
			// A running MCP server looks for changes to the vault file.
			if err := h.save(); err != nil {
				return err
			}
			h.syncDaemon(cfg, name)

			fmt.Printf("%s may now be used for: %s.\n", name, cfg.Describe(name))
			return nil
		},
	}
	flags.register(cmd)
	return cmd
}

func splitTrim(s string) []string {
	parts := strings.Split(s, ",")
	var result []string
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			result = append(result, p)
		}
	}
	return result
}
