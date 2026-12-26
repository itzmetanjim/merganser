//go:build unix

package ai

import (
	"os/exec"
	"syscall"
)

// group makes a timeout end the programs that the agent started too.
func group(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.Cancel = func() error { return syscall.Kill(-c.Process.Pid, syscall.SIGKILL) }
}
