//go:build !unix

package orchestrator

import "os/exec"

func killGroup(cmd *exec.Cmd) {}
