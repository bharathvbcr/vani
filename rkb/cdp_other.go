//go:build !(darwin || linux || freebsd || netbsd || openbsd)

package main

import (
	"os"
	"os/exec"
)

// attachCDPPipes is unavailable on platforms without ExtraFiles fd inheritance.
func attachCDPPipes(*exec.Cmd) (*os.File, *os.File, func(), error) {
	return nil, nil, nil, errCDPUnsupported
}
