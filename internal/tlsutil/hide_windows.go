//go:build windows

package tlsutil

import (
	"os/exec"
	"syscall"
)

// hideConsoleWindow hides the console window spawned for keytool/openssl.
func hideConsoleWindow(cmd *exec.Cmd) *exec.Cmd {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
	return cmd
}
