//go:build windows

package executor

import "os/exec"

func shellCommand(command string) (string, []string) {
	return "cmd", []string{"/C", command}
}

func killWithChildren(*exec.Cmd) {}
