//go:build !unix

package agentcli

import "os/exec"

// ownGroup leaves the default: cancelling kills the CLI process itself.
func ownGroup(*exec.Cmd) {}
