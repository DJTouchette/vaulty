package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/djtouchette/vaulty/internal/daemon"
	"github.com/djtouchette/vaulty/internal/policy"
	"github.com/djtouchette/vaulty/internal/vault"
	"github.com/spf13/cobra"
)

// startTimeout covers unlocking several vaults on a slow machine.
const startTimeout = 30 * time.Second

func newStartCmd() *cobra.Command {
	var foreground, passphraseStdin bool
	var extraVaults string

	cmd := &cobra.Command{
		Use:   "start",
		Short: "Start the Vaulty daemon",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if st, running := daemon.Running(); running {
				return fmt.Errorf("daemon already running (pid %d)", st.PID)
			}

			cfg, err := policy.LoadOrDefault("")
			if err != nil {
				return err
			}

			if passphraseStdin {
				line, err := bufio.NewReader(os.Stdin).ReadString('\n')
				if err != nil {
					return fmt.Errorf("reading passphrase: %w", err)
				}
				startPassphrase = strings.TrimSuffix(line, "\n")
				noPrompt = true
			}

			vaultPath := resolveVaultPath(cfg.Vault.Path)
			h, err := openVault(vaultPath)
			if err != nil {
				return err
			}

			if !foreground {
				h.Vault.Zero() // Don't keep secrets in this process
				return startBackground(cmd, h.Passphrase, extraVaults)
			}

			vaults := map[string]*vault.Vault{"": h.Vault}
			sources := map[string]daemon.Source{"": h.source()}
			for _, name := range splitTrim(extraVaults) {
				if name == vaultName {
					continue // already loaded as the default
				}
				nh, err := openVault(vault.ResolveVaultPath(name, cfg.Vault.Path))
				if err != nil {
					return fmt.Errorf("opening vault %q: %w", name, err)
				}
				vaults[name] = nh.Vault
				sources[name] = nh.source()
			}

			d, err := daemon.New(vaults, cfg)
			if err != nil {
				return err
			}
			d.SetDefaultName(vaultName)
			for name, src := range sources {
				d.SetSource(name, src)
			}
			fmt.Printf("Vaulty daemon started (pid %d)\n", os.Getpid())
			return d.Run(context.Background())
		},
	}

	cmd.Flags().BoolVar(&foreground, "foreground", false, "run in foreground (don't daemonize)")
	cmd.Flags().StringVar(&extraVaults, "vaults", "", "additional named vaults to load (comma-separated)")
	cmd.Flags().BoolVar(&passphraseStdin, "passphrase-stdin", false, "read the passphrase from the first line of stdin")
	return cmd
}

// startBackground runs this command again as a detached daemon and waits until
// it answers.
func startBackground(cmd *cobra.Command, passphrase, extraVaults string) error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("finding executable: %w", err)
	}

	// Vaulty can be a subcommand of another program, such as 'rivet vaulty'.
	args := append(strings.Fields(cmd.CommandPath())[1:], "--foreground")
	if identityFile != "" {
		args = append(args, "--identity", identityFile)
	}
	if vaultName != "" {
		args = append(args, "--vault", vaultName)
	}
	if extraVaults != "" {
		args = append(args, "--vaults", extraVaults)
	}

	child := exec.Command(exe, args...)
	// The passphrase goes through a pipe. In the environment, every process of
	// this user could read it for as long as the daemon runs.
	child.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "VAULTY_PASSPHRASE=") })
	if passphrase != "" {
		child.Args = append(child.Args, "--passphrase-stdin")
		child.Stdin = strings.NewReader(passphrase + "\n")
	}
	detach(child)

	logPath := daemon.LogPath()
	if err := os.MkdirAll(filepath.Dir(logPath), 0700); err != nil {
		return fmt.Errorf("creating config directory: %w", err)
	}
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return fmt.Errorf("opening daemon log: %w", err)
	}
	defer logFile.Close()
	child.Stdout, child.Stderr = logFile, logFile

	if err := child.Start(); err != nil {
		return fmt.Errorf("starting daemon: %w", err)
	}
	exited := make(chan struct{})
	go func() {
		child.Wait()
		close(exited)
	}()

	timeout := time.After(startTimeout)
	for {
		if st, running := daemon.Running(); running && st.PID == child.Process.Pid {
			fmt.Printf("Vaulty daemon started (pid %d)\n", st.PID)
			if st.Socket != "" {
				fmt.Printf("Listening on %s\n", st.Socket)
			}
			if st.Port > 0 {
				fmt.Printf("Listening on http://127.0.0.1:%d\n", st.Port)
			}
			return nil
		}
		select {
		case <-exited:
			output, _ := os.ReadFile(logPath)
			return fmt.Errorf("the daemon did not start:\n%s", strings.TrimSpace(string(output)))
		case <-timeout:
			child.Process.Kill()
			return errors.New("the daemon did not start in time; see " + logPath)
		case <-time.After(50 * time.Millisecond):
		}
	}
}
