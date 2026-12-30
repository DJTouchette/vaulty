package cli

import (
	"fmt"
	"os"

	"github.com/djtouchette/vaulty/internal/daemon"
	"github.com/djtouchette/vaulty/internal/policy"
	"github.com/spf13/cobra"
)

func newExecCmd() *cobra.Command {
	var secrets []string

	cmd := &cobra.Command{
		Use:   "exec [--secret NAME]... -- <command> [args...]",
		Short: "Run a command with secrets injected as environment variables",
		Long: `Runs a command with secrets in its environment, in the current directory, and
removes their values from its output. It keeps running until it finishes or you
interrupt it.

Quote $NAME so your own shell leaves it alone; Vaulty fills it in:
  vaulty exec --secret DATABASE_URL -- psql '$DATABASE_URL' -c 'select 1'

A single argument is treated as a command line. For a secret that is not limited
to certain commands it can use the shell:
  vaulty exec --secret TOKEN -- 'my-tool | head'`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return fmt.Errorf("command required after --")
			}
			if len(secrets) == 0 {
				return fmt.Errorf("at least one --secret is required")
			}

			cfg, err := policy.LoadOrDefault("")
			if err != nil {
				return err
			}

			client := daemon.NewClient(cfg.Vault.Socket, cfg.Vault.HTTPPort)

			cwd, err := os.Getwd()
			if err != nil {
				return fmt.Errorf("getting working directory: %w", err)
			}

			req := daemon.Request{Action: "exec", Secrets: secrets, WorkDir: cwd, Vault: vaultName}
			if len(args) == 1 {
				req.Command = args[0]
			} else {
				req.Args = args
			}
			resp, err := client.Send(req)
			if err != nil {
				return err
			}

			if resp.Error != "" {
				return fmt.Errorf("%s", resp.Error)
			}

			if resp.Stdout != "" {
				fmt.Print(resp.Stdout)
			}
			if resp.Stderr != "" {
				fmt.Fprint(os.Stderr, resp.Stderr)
			}

			if resp.ExitCode != nil && *resp.ExitCode != 0 {
				os.Exit(*resp.ExitCode)
			}
			return nil
		},
	}

	cmd.Flags().StringArrayVar(&secrets, "secret", nil, "secret names to inject")
	return cmd
}
