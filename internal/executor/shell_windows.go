//go:build windows

package executor

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

func shellCommand(command string) (string, []string) {
	return "cmd", []string{"/C", command}
}

func killWithChildren(cmd *exec.Cmd) {
	cmd.Cancel = func() error {
		return exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid)).Run()
	}
}

// checkDirect refuses arguments that would run something else. Windows hands a
// batch file, which is what npx and most launchers are, to cmd.exe, and cmd.exe
// reads its arguments as shell text.
func checkDirect(program string, args []string) error {
	path, err := exec.LookPath(program)
	if err != nil {
		return err
	}
	ext := strings.ToLower(filepath.Ext(path))
	if ext != ".cmd" && ext != ".bat" {
		return nil
	}
	for _, a := range args {
		if strings.ContainsAny(a, "&|<>^%\"!\r\n") {
			return fmt.Errorf("%s is a batch file, and an argument contains characters that cmd.exe would interpret", program)
		}
	}
	return nil
}
