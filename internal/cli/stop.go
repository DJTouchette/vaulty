package cli

import (
	"errors"
	"fmt"
	"time"

	"github.com/djtouchette/vaulty/internal/daemon"
	"github.com/djtouchette/vaulty/internal/policy"
	"github.com/spf13/cobra"
)

var errNotRunning = errors.New("the daemon is not running")

func newStopCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "stop",
		Short: "Stop the Vaulty daemon",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			st, running := daemon.Running()
			if !running {
				return errNotRunning
			}
			if err := daemon.StopProcess(st.PID); err != nil {
				return fmt.Errorf("stopping pid %d: %w", st.PID, err)
			}
			for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
				if !st.Alive() {
					fmt.Println("Daemon stopped. Secrets cleared from memory.")
					return nil
				}
			}
			return fmt.Errorf("the daemon (pid %d) has not stopped yet", st.PID)
		},
	}
}

func newReloadCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "reload",
		Short: "Apply edits to vaulty.toml to the running daemon",
		Long: `Makes the running daemon read the vault and policy file again.

Commands that change a secret do this themselves. You need it after editing
vaulty.toml by hand. It asks for whatever unlocks the vault, because editing the
file alone must not be enough to loosen a limit.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if _, running := daemon.Running(); !running {
				return errNotRunning
			}
			cfg, err := policy.LoadOrDefault("")
			if err != nil {
				return err
			}
			h, err := openVault(resolveVaultPath(cfg.Vault.Path))
			if err != nil {
				return err
			}
			h.Vault.Zero()
			changes, err := h.reloadDaemon(cfg, true, nil)
			if err != nil {
				return err
			}
			fmt.Println("Daemon reloaded.")
			for _, c := range changes {
				fmt.Println("  " + c)
			}
			return nil
		},
	}
}
