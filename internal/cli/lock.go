package cli

import (
	"fmt"
	"path/filepath"

	"github.com/djtouchette/vaulty/internal/fsutil"
	"github.com/djtouchette/vaulty/internal/vault"
	"github.com/spf13/cobra"
)

// oneAtATime makes a command that changes the vault or its policy wait for any
// other, because each one reads the whole file, changes it and writes it back.
func oneAtATime(cmd *cobra.Command) *cobra.Command {
	if run := cmd.RunE; run != nil {
		cmd.RunE = func(c *cobra.Command, args []string) error {
			unlock, err := fsutil.Lock(filepath.Join(vault.AbsPath("~/.config/vaulty"), "lock"))
			if err != nil {
				return fmt.Errorf("another vaulty command is changing the vault: %w", err)
			}
			defer unlock()
			return run(c, args)
		}
	}
	for _, sub := range cmd.Commands() {
		oneAtATime(sub)
	}
	return cmd
}
