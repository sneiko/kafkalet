//go:build !windows

package tlsutil

import "os/exec"

// hideConsoleWindow is a no-op outside Windows (no console window is spawned).
func hideConsoleWindow(cmd *exec.Cmd) *exec.Cmd {
	return cmd
}
