//go:build !unix

package runner

import "os/exec"

func group(*exec.Cmd) {}

func signal(x *exec.Cmd, how string) {
	if x.Process != nil && how != "int" {
		x.Process.Kill()
	}
}
