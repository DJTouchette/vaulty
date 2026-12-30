package cli

import (
	"fmt"
	"os"

	"github.com/djtouchette/vaulty/internal/audit"
	"github.com/djtouchette/vaulty/internal/mcp"
	"github.com/djtouchette/vaulty/internal/policy"
	"github.com/djtouchette/vaulty/internal/vault"
	"github.com/spf13/cobra"
)

func newMCPCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "mcp",
		Short: "MCP server commands",
		Long:  "Commands for the Vaulty MCP server: start the server or initialize client config.",
	}

	cmd.AddCommand(newMCPStartCmd())
	cmd.AddCommand(newMCPInitCmd())

	return cmd
}

func newMCPStartCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "start",
		Short: "Start Vaulty as an MCP server (stdio transport)",
		Long:  "Starts Vaulty as an MCP server for direct integration with Claude Code, Cursor, etc. Communicates via JSON-RPC over stdin/stdout.",
		RunE: func(cmd *cobra.Command, args []string) error {
			noPrompt = true // stdin carries the protocol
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

			logger, err := audit.NewLogger("~/.config/vaulty/audit.log")
			if err != nil {
				return err
			}
			defer logger.Close()

			handler := mcp.NewHandler(h.Vault, cfg, logger)
			handler.ReloadFrom(vault.AbsPath(vaultPath), func() (*vault.Vault, *policy.Config, error) {
				v, err := h.reopen()
				if err != nil {
					return nil, nil, err
				}
				cfg, err := policy.LoadOrDefault("")
				return v, cfg, err
			})
			resources := mcp.NewResourceHandler(h.Vault, cfg, logger)
			server := mcp.NewServer(handler, resources, os.Stdin, os.Stdout)

			fmt.Fprintln(os.Stderr, "Vaulty MCP server started")
			return server.Run()
		},
	}
}
