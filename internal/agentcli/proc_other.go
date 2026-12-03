//go:build !unix && !windows

package agentcli

import "os/exec"

// processGroup is no group: cancelling kills the CLI process itself.
type processGroup struct{}

// ownGroup leaves the default: cancelling kills the CLI process itself.
func ownGroup(*exec.Cmd) processGroup { return processGroup{} }

func (processGroup) started() error { return nil }

func (processGroup) close() {}
