//go:build memory_acceptance && unix

package acceptance

import (
	"os/exec"
	"syscall"
)

// Each child leads its own process group. Cancellation and cleanup must
// never target the test runner's or another rig's process group.
func isolateCommand(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return signalGroup(cmd, syscall.SIGKILL) }
}

func interruptChild(cmd *exec.Cmd) error { return signalGroup(cmd, syscall.SIGINT) }

func signalGroup(cmd *exec.Cmd, sig syscall.Signal) error {
	if err := cmd.Process.Signal(syscall.Signal(0)); err != nil {
		return err
	}
	return syscall.Kill(-cmd.Process.Pid, sig)
}
