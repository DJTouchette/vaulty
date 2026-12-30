package executor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/djtouchette/vaulty/internal/policy"
	"github.com/djtouchette/vaulty/internal/proxy"
)

// Result holds the result of an executed command.
type Result struct {
	ExitCode int
	Stdout   string
	Stderr   string
}

// Spec describes a command that policy has already allowed.
type Spec struct {
	Line    string        // run by the shell when Argv is nil
	Argv    []policy.Word // run directly
	Secrets map[string]string
	WorkDir string
}

// vaultCredentials unlock the whole vault. A command gets the secrets it was
// granted, so it must never inherit these from the daemon or MCP server.
var vaultCredentials = []string{"VAULTY_PASSPHRASE", "VAULTY_IDENTITY"}

// Run executes a command with secrets injected as environment variables and
// redacts its output. Cancelling ctx stops the command and its children.
func Run(ctx context.Context, spec Spec, redactor *proxy.Redactor) (*Result, error) {
	var name string
	var args []string
	if spec.Argv != nil {
		for _, w := range spec.Argv {
			args = append(args, w.Expand(spec.Secrets))
		}
		name, args = args[0], args[1:]
		if err := checkDirect(name, args); err != nil {
			return nil, err
		}
	} else {
		name, args = shellCommand(spec.Line)
	}

	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = environ(spec.Secrets)
	cmd.Dir = spec.WorkDir
	cmd.WaitDelay = 5 * time.Second
	killWithChildren(cmd)

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	exitCode := 0
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		switch {
		case ctx.Err() != nil:
			return nil, fmt.Errorf("command stopped: %w", ctx.Err())
		case errors.As(err, &exitErr):
			exitCode = exitErr.ExitCode()
		case errors.Is(err, exec.ErrWaitDelay):
			// It finished, but left a background process holding its output.
		default:
			return nil, fmt.Errorf("executing command: %s", redactor.RedactString(err.Error()))
		}
	}

	return &Result{
		ExitCode: exitCode,
		Stdout:   redactor.RedactString(stdout.String()),
		Stderr:   redactor.RedactString(stderr.String()),
	}, nil
}

func environ(secrets map[string]string) []string {
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		_, replaced := secrets[name]
		return replaced || slices.Contains(vaultCredentials, strings.ToUpper(name))
	})
	for name, value := range secrets {
		env = append(env, name+"="+value)
	}
	return env
}
