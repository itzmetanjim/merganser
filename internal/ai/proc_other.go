//go:build !unix

package ai

import "os/exec"

func group(*exec.Cmd) {}
