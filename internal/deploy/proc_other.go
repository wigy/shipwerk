//go:build !unix

package deploy

import (
	"os"
	"os/exec"
)

func detach(cmd *exec.Cmd) {}

func alive(pid int) bool {
	p, err := os.FindProcess(pid)
	return err == nil && p.Signal(os.Signal(nil)) == nil
}

func signalGroup(pid int, kill bool) {
	if p, err := os.FindProcess(pid); err == nil {
		p.Kill()
	}
}
