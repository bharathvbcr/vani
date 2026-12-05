//go:build unix

package agentcli

import (
	"os/exec"
	"syscall"
)

// processGroup is the CLI's process group, which needs nothing after start.
type processGroup struct{}

// ownGroup puts the CLI in a process group of its own and makes cancelling it
// kill that whole group, so a helper the CLI started cannot hold the pipes open.
func ownGroup(cmd *exec.Cmd) processGroup {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	return processGroup{}
}

// started has nothing to do: the group was set at creation.
func (processGroup) started() error { return nil }

func (processGroup) close() {}
