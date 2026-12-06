//go:build !unix

package render

import "os/exec"

// setProcAttrs does nothing here (the Windows build is untested).
func setProcAttrs(*exec.Cmd) {}

// interrupt stops Blender at once: there is no SIGINT to send.
func interrupt(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

// kill stops Blender at once.
func kill(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

// lowerPriority does nothing here.
func lowerPriority(int) {}
