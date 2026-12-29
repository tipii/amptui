//go:build !unix

// Package detach starts programs away from amptui's terminal.
package detach

import "os/exec"

// Command is a no-op without Unix sessions.
func Command(cmd *exec.Cmd) *exec.Cmd { return cmd }
