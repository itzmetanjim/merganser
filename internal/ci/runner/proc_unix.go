//go:build unix

package runner

import (
	"os/exec"
	"syscall"
)

func group(x *exec.Cmd) { x.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }

func signal(x *exec.Cmd, how string) {
	s := map[string]syscall.Signal{"int": syscall.SIGINT, "term": syscall.SIGTERM, "kill": syscall.SIGKILL}[how]
	if x.Process != nil {
		syscall.Kill(-x.Process.Pid, s)
	}
}
