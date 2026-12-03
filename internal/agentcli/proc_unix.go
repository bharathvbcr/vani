//go:build unix

package agentcli

import (
	"os/exec"
	"syscall"
)

// ownGroup puts the CLI in a process group of its own and makes cancelling it
// kill that whole group, so a helper the CLI started cannot hold the pipes open.
func ownGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}
