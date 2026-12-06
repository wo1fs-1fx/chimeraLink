//go:build unix

package render

import (
	"os/exec"
	"syscall"
)

// setProcAttrs starts Blender in a process group of its own, so signals reach every
// process it starts and none of ours.
func setProcAttrs(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// interrupt sends SIGINT to Blender's process group.
func interrupt(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGINT)
	}
}

// kill sends SIGKILL to Blender's process group.
func kill(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}

// lowerPriority gives Blender's process group nice 10, so the computer stays usable
// while it renders. Best effort.
func lowerPriority(pid int) {
	_ = syscall.Setpriority(syscall.PRIO_PGRP, pid, 10)
}
