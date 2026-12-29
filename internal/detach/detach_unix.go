//go:build unix

// Package detach starts programs away from amptui's terminal.
package detach

import (
	"os/exec"
	"syscall"
)

// Command makes cmd run in a new session, without a controlling terminal:
// it can't touch the one amptui draws on, and outlives it closing.
func Command(cmd *exec.Cmd) *exec.Cmd {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return cmd
}
