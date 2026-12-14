//go:build memory_acceptance && !unix

package acceptance

import (
	"os"
	"os/exec"
)

// Non-Unix systems retain CommandContext's direct child cancellation.
func isolateCommand(cmd *exec.Cmd)       { cmd.Cancel = func() error { return cmd.Process.Kill() } }
func interruptChild(cmd *exec.Cmd) error { return cmd.Process.Signal(os.Interrupt) }
