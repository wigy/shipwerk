//go:build !unix

package localdev

import "os/exec"

func killGroup(cmd *exec.Cmd) {}
