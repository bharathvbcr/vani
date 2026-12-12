//go:build darwin || linux || freebsd || netbsd || openbsd

package main

import (
	"os"
	"os/exec"
)

// attachCDPPipes wires Chrome's --remote-debugging-pipe file descriptors:
// ExtraFiles[0] is fd 3 (Chrome reads CDP commands), ExtraFiles[1] is fd 4
// (Chrome writes CDP responses and events).
func attachCDPPipes(cmd *exec.Cmd) (writePipe *os.File, readPipe *os.File, closeChildEnds func(), err error) {
	inR, inW, err := os.Pipe()
	if err != nil {
		return nil, nil, nil, err
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		_ = inR.Close()
		_ = inW.Close()
		return nil, nil, nil, err
	}
	cmd.ExtraFiles = []*os.File{inR, outW}
	return inW, outR, func() {
		_ = inR.Close()
		_ = outW.Close()
	}, nil
}
