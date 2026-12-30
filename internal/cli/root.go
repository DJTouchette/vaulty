package cli

import (
	"github.com/spf13/cobra"
)

// identityFile is set by the --identity persistent flag.
var identityFile string

// vaultName is set by the --vault persistent flag.
var vaultName string

func NewRootCmd(version string) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "vaulty",
		Short:   "Secrets proxy for AI coding agents",
		Long:    "A local-only CLI daemon that acts as a secrets proxy for AI coding agents, so agents can make authenticated API calls without ever seeing raw credentials.",
		Version: version,
	}

	cmd.PersistentFlags().StringVarP(&identityFile, "identity", "i", "", "age identity (private key) file for team vault decryption")
	cmd.PersistentFlags().StringVarP(&vaultName, "vault", "V", "", "named vault to use (stored in vaults/<name>.age)")

	cmd.AddCommand(
		oneAtATime(newInitCmd()),
		oneAtATime(newSetCmd()),
		oneAtATime(newAllowCmd()),
		newListCmd(),
		oneAtATime(newRemoveCmd()),
		oneAtATime(newRotateCmd()),
		newStartCmd(),
		newStopCmd(),
		newReloadCmd(),
		newProxyCmd(),
		newExecCmd(),
		newMCPCmd(),
		newKeychainCmd(),
		oneAtATime(newTeamCmd()),
		newExportCmd(),
		oneAtATime(newImportCmd()),
		newBackendCmd(),
		oneAtATime(newImportEnvCmd()),
		newExportEnvCmd(),
		oneAtATime(newImportRailsCmd()),
		newExportRailsCmd(),
		oneAtATime(newImportDockerCmd()),
		newExportDockerCmd(),
		oneAtATime(newImportK8sCmd()),
		newExportK8sCmd(),
	)

	quietRuntimeErrors(cmd)
	return cmd
}

// quietRuntimeErrors prints a command's usage only when it was called wrongly,
// not when it was called correctly and failed.
func quietRuntimeErrors(cmd *cobra.Command) {
	if run := cmd.RunE; run != nil {
		cmd.RunE = func(c *cobra.Command, args []string) error {
			c.SilenceUsage = true
			return run(c, args)
		}
	}
	for _, sub := range cmd.Commands() {
		quietRuntimeErrors(sub)
	}
}
