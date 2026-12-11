//go:build unix

package deploy

import (
	"os/exec"
	"syscall"
)

// detach runs cmd in its own session, so it outlives Shipwerk and its
// children can be stopped together.
func detach(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }

func alive(pid int) bool { return syscall.Kill(pid, 0) == nil }

// signalGroup terminates (or kills) the process group of pid.
func signalGroup(pid int, kill bool) {
	sig := syscall.SIGTERM
	if kill {
		sig = syscall.SIGKILL
	}
	syscall.Kill(-pid, sig)
}
